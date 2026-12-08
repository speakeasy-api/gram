package remotemcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/feature"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions"
	remotesessionsrepo "github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	maxPinnedScopes     = 100
	maxPinnedScopeBytes = 256
)

// ErrNotRemoteBacked reports an MCP server with no remote MCP server behind it,
// so it has no protected resource to pin scopes on.
var ErrNotRemoteBacked = errors.New("mcp server is not backed by a remote mcp server")

// pinnableServer is a remote-backed MCP server and the protected resource its logins are for.
type pinnableServer struct {
	server      mcpserversrepo.McpServer
	resourceURL string
}

func (s *Service) GetServerScopes(ctx context.Context, payload *gen.GetServerScopesPayload) (*gen.RemoteMcpServerScopes, error) {
	authCtx, logger, mcpServerID, err := s.authorizeServerScopes(ctx, authz.MCPServerRef.Read, payload.McpServerID)
	if err != nil {
		return nil, err
	}
	target, err := loadPinnableServer(ctx, s.db, logger, *authCtx.ProjectID, mcpServerID)
	if err != nil {
		return nil, err
	}
	sharing, err := s.listSharingServers(ctx, logger, authCtx, target)
	if err != nil {
		return nil, err
	}
	return readServerScopes(ctx, s.db, logger, authCtx.ActiveOrganizationID, *authCtx.ProjectID, target, sharing, s.canPin(ctx, logger, authCtx, target, sharing), feature.UpstreamIssuerFromAssociations(ctx, s.features, authCtx.ActiveOrganizationID))
}

func (s *Service) SetServerScopePin(ctx context.Context, payload *gen.SetServerScopePinPayload) (*gen.RemoteMcpServerScopes, error) {
	authCtx, logger, mcpServerID, err := s.authorizeServerScopes(ctx, authz.MCPServerRef.Write, payload.McpServerID)
	if err != nil {
		return nil, err
	}
	scopes, err := normalizePinnedScopes(payload.Scopes)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error())
	}
	target, err := loadPinnableServer(ctx, s.db, logger, *authCtx.ProjectID, mcpServerID)
	if err != nil {
		return nil, err
	}
	// Before the transaction: Require can write through the pool, which a request holding the resource lock must never wait on.
	sharing, err := s.authorizeSharingServers(ctx, logger, authCtx, target)
	if err != nil {
		return nil, err
	}
	return commitScopePin(ctx, s.db, s.audit, logger, s.beforeScopePinLock, scopePinWrite{
		organizationID:   authCtx.ActiveOrganizationID,
		projectID:        *authCtx.ProjectID,
		actor:            urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID),
		actorDisplayName: authCtx.Email,
		target:           target,
		authorized:       sharing,
		scopes:           scopes,
		fromAssociations: feature.UpstreamIssuerFromAssociations(ctx, s.features, authCtx.ActiveOrganizationID),
		staffOffers:      false,
	})
}

type scopePinWrite struct {
	organizationID   string
	projectID        uuid.UUID
	actor            urn.Principal
	actorDisplayName *string
	target           pinnableServer

	// authorized is the sharing set the caller was cleared for; the write
	// refuses if it changed before the lock was taken.
	authorized []uuid.UUID
	scopes     []string

	// fromAssociations decides ownership of the resource in the returned view
	// from each client's associated servers.
	fromAssociations bool
	staffOffers      bool
}

// commitScopePin writes the pin in its own transaction and returns the view as
// it stands afterwards. beforeLock runs inside the transaction before it locks
// anything; tests only, nil otherwise.
func commitScopePin(ctx context.Context, db *pgxpool.Pool, auditLogger *audit.Logger, logger *slog.Logger, beforeLock func(), w scopePinWrite) (*gen.RemoteMcpServerScopes, error) {
	dbtx, err := db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	if beforeLock != nil {
		beforeLock()
	}
	row, err := writeScopePin(ctx, dbtx, auditLogger, logger, w)
	if err != nil {
		return nil, err
	}
	// Commit before the response reads the pool, releasing the lock and connection even for a no-op.
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	cached := remotesessions.ResourceScopesFromRow(row, true)
	shared := sharedServerCount(w.authorized, w.target)
	if w.staffOffers {
		return staffServerScopes(ctx, db, logger, w.organizationID, w.projectID, w.target, cached, shared)
	}
	return serverScopes(ctx, db, logger, w.organizationID, w.projectID, w.target, shared, true, cached, w.fromAssociations)
}

// writeScopePin runs only on dbtx: a second pool connection taken while holding
// the resource lock can starve requests queued on it. It returns the resource
// row as committed, nil when there is none.
func writeScopePin(ctx context.Context, dbtx pgx.Tx, auditLogger *audit.Logger, logger *slog.Logger, w scopePinWrite) (*repo.RemoteProtectedResource, error) {
	projectID := w.projectID
	q := repo.New(dbtx)
	url, err := q.GetRemoteURLForMcpServerForShare(ctx, repo.GetRemoteURLForMcpServerForShareParams{McpServerID: w.target.server.ID, ProjectID: projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeNotFound, err, "mcp server is not backed by a remote mcp server").LogError(ctx, logger)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get remote url for mcp server").LogError(ctx, logger)
	}
	if url != w.target.resourceURL {
		return nil, oops.E(oops.CodeConflict, nil, "the mcp server's url changed while saving; reload and try again").LogError(ctx, logger)
	}
	if err := q.AcquireRemoteProtectedResourceLock(ctx, repo.AcquireRemoteProtectedResourceLockParams{ProjectID: projectID, ResourceIdentifier: w.target.resourceURL}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock protected resource").LogError(ctx, logger)
	}
	sharing, err := q.ListMcpServerIDsByRemoteURL(ctx, repo.ListMcpServerIDsByRemoteURLParams{ProjectID: projectID, Url: w.target.resourceURL})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers sharing the protected resource").LogError(ctx, logger)
	}
	if !slices.Equal(sharing, w.authorized) {
		return nil, oops.E(oops.CodeConflict, nil, "the mcp servers sharing this url changed while saving; reload and try again").LogError(ctx, logger)
	}

	var existing *repo.RemoteProtectedResource
	row, err := q.GetRemoteProtectedResource(ctx, repo.GetRemoteProtectedResourceParams{ProjectID: projectID, ResourceIdentifier: w.target.resourceURL})
	switch {
	case err == nil:
		existing = &row
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return nil, oops.E(oops.CodeUnexpected, err, "get protected resource").LogError(ctx, logger)
	}
	var before []string
	if existing != nil {
		before = existing.ScopeOverride
	}
	if slices.Equal(before, w.scopes) {
		return existing, nil
	}

	updated, err := q.UpsertRemoteProtectedResourceScopeOverride(ctx, repo.UpsertRemoteProtectedResourceScopeOverrideParams{
		ProjectID:          projectID,
		OrganizationID:     w.organizationID,
		ResourceIdentifier: w.target.resourceURL,
		ScopeOverride:      w.scopes,
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "pin protected resource scopes").LogError(ctx, logger)
	}

	affected := make([]string, 0, len(sharing))
	for _, id := range sharing {
		affected = append(affected, id.String())
	}
	if err := auditLogger.LogMcpServerScopePinUpdate(ctx, dbtx, audit.LogMcpServerScopePinUpdateEvent{
		OrganizationID:       w.organizationID,
		ProjectID:            projectID,
		Actor:                w.actor,
		ActorDisplayName:     w.actorDisplayName,
		ActorSlug:            nil,
		McpServerURN:         urn.NewMcpServer(w.target.server.ID),
		McpServerName:        conv.FromPGTextOrEmpty[string](w.target.server.Name),
		McpServerSlug:        conv.FromPGTextOrEmpty[string](w.target.server.Slug),
		ResourceURL:          w.target.resourceURL,
		AffectedMcpServerIDs: affected,
		ScopesBefore:         before,
		ScopesAfter:          updated.ScopeOverride,
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log scope pin update").LogError(ctx, logger)
	}
	return &updated, nil
}

// authorizeServerScopes requires permission on the server: mcp:read to view, mcp:write to pin.
func (s *Service) authorizeServerScopes(ctx context.Context, permission func(authz.MCPServerRef) authz.Check, rawID string) (*contextvalues.AuthContext, *slog.Logger, uuid.UUID, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, nil, uuid.Nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))
	mcpServerID, err := uuid.Parse(rawID)
	if err != nil {
		return nil, nil, uuid.Nil, oops.E(oops.CodeBadRequest, err, "invalid mcp server id").LogError(ctx, logger)
	}
	if err := s.authz.Require(ctx, permission(authz.MCPServer(authz.MCPServerIDOf(mcpServerID), authz.ProjectIDOf(*authCtx.ProjectID)))); err != nil {
		return nil, nil, uuid.Nil, err
	}
	return authCtx, logger, mcpServerID, nil
}

// listSharingServers lists every live server sharing the target's upstream URL, the target included.
func (s *Service) listSharingServers(ctx context.Context, logger *slog.Logger, authCtx *contextvalues.AuthContext, target pinnableServer) ([]uuid.UUID, error) {
	sharing, err := repo.New(s.db).ListMcpServerIDsByRemoteURL(ctx, repo.ListMcpServerIDsByRemoteURLParams{ProjectID: *authCtx.ProjectID, Url: target.resourceURL})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list mcp servers sharing the protected resource").LogError(ctx, logger)
	}
	return sharing, nil
}

// authorizeSharingServers requires mcp:write on every live server sharing the
// target's upstream URL: the pin is keyed by resource, so it applies to all of them.
func (s *Service) authorizeSharingServers(ctx context.Context, logger *slog.Logger, authCtx *contextvalues.AuthContext, target pinnableServer) ([]uuid.UUID, error) {
	sharing, err := s.listSharingServers(ctx, logger, authCtx, target)
	if err != nil {
		return nil, err
	}
	checks := make([]authz.Check, 0, len(sharing))
	for _, id := range sharing {
		if id == target.server.ID {
			continue
		}
		checks = append(checks, authz.MCPServer(authz.MCPServerIDOf(id), authz.ProjectIDOf(*authCtx.ProjectID)).Write())
	}
	if len(checks) > 0 {
		if err := s.authz.Require(ctx, checks...); err != nil {
			return nil, err
		}
	}
	return sharing, nil
}

// canPin reports whether the caller holds mcp:write on every sharing server
// (the target included) without recording a denial; failures read as false.
func (s *Service) canPin(ctx context.Context, logger *slog.Logger, authCtx *contextvalues.AuthContext, target pinnableServer, sharing []uuid.UUID) bool {
	checks := []authz.Check{authz.MCPServer(authz.MCPServerIDOf(target.server.ID), authz.ProjectIDOf(*authCtx.ProjectID)).Write()}
	for _, id := range sharing {
		if id == target.server.ID {
			continue
		}
		checks = append(checks, authz.MCPServer(authz.MCPServerIDOf(id), authz.ProjectIDOf(*authCtx.ProjectID)).Write())
	}
	decisions, err := s.authz.Decide(authz.WithoutChallenges(ctx), checks...)
	if err != nil {
		logger.WarnContext(ctx, "evaluate scope pin access", attr.SlogError(err))
		return false
	}
	return decisions.AllAllowed
}

func sharedServerCount(sharing []uuid.UUID, target pinnableServer) int {
	n := 0
	for _, id := range sharing {
		if id != target.server.ID {
			n++
		}
	}
	return n
}

func loadPinnableServer(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, projectID, mcpServerID uuid.UUID) (pinnableServer, error) {
	server, err := mcpserversrepo.New(db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: mcpServerID, ProjectID: projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return pinnableServer{}, oops.E(oops.CodeNotFound, err, "mcp server not found").LogError(ctx, logger)
	}
	if err != nil {
		return pinnableServer{}, oops.E(oops.CodeUnexpected, err, "get mcp server").LogError(ctx, logger)
	}
	resourceURL, err := remotesessionsrepo.New(db).GetRemoteURLForMcpServer(ctx, remotesessionsrepo.GetRemoteURLForMcpServerParams{McpServerID: mcpServerID, ProjectID: projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return pinnableServer{}, oops.E(oops.CodeNotFound, ErrNotRemoteBacked, "%s", ErrNotRemoteBacked.Error()).LogError(ctx, logger)
	}
	if err != nil {
		return pinnableServer{}, oops.E(oops.CodeUnexpected, err, "get remote url for mcp server").LogError(ctx, logger)
	}
	return pinnableServer{server: server, resourceURL: resourceURL}, nil
}

// readServerScopes reads the cached resource row and resolves the view from it.
func readServerScopes(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, organizationID string, projectID uuid.UUID, target pinnableServer, sharing []uuid.UUID, canPin, fromAssociations bool) (*gen.RemoteMcpServerScopes, error) {
	cached, _, err := remotesessions.CachedResourceScopes(ctx, db, projectID, target.resourceURL, true)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get protected resource").LogError(ctx, logger)
	}
	return serverScopes(ctx, db, logger, organizationID, projectID, target, sharedServerCount(sharing, target), canPin, cached, fromAssociations)
}

// serverScopes resolves what a login through each bound client would request
// now from the cached resource row, as the consent card does; it never probes.
// fromAssociations decides ownership of the resource from each client's
// associated servers, as logins do under the same flag.
func serverScopes(ctx context.Context, db *pgxpool.Pool, logger *slog.Logger, organizationID string, projectID uuid.UUID, target pinnableServer, sharedServers int, canPin bool, cached remotesessions.ResourceScopes, fromAssociations bool) (*gen.RemoteMcpServerScopes, error) {
	clients := []*gen.RemoteMcpServerClientScopes{}
	if target.server.UserSessionIssuerID.Valid {
		var err error
		clients, err = clientScopes(ctx, db, projectID, organizationID, target, cached, fromAssociations)
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "resolve client scopes").LogError(ctx, logger)
		}
	}

	return serverScopeView(target.resourceURL, cached, clients, sharedServers, canPin), nil
}

func serverScopeView(resourceURL string, cached remotesessions.ResourceScopes, clients []*gen.RemoteMcpServerClientScopes, sharedServers int, canPin bool) *gen.RemoteMcpServerScopes {
	return &gen.RemoteMcpServerScopes{
		ResourceURL:           resourceURL,
		PinnedScopes:          conv.DefaultSlice(cached.Pin, []string{}),
		AdvertisedScopesKnown: cached.ScopesSupported != nil,
		AdvertisedScopes:      cached.ScopesSupported,
		ChallengeScopes:       conv.DefaultSlice(cached.ChallengeScopes, []string{}),
		DiscoveryEnabled:      cached.UseDiscovered,
		Clients:               clients,
		SharedServerCount:     sharedServers,
		CanPin:                canPin,
	}
}

func clientScopes(ctx context.Context, db *pgxpool.Pool, projectID uuid.UUID, orgID string, target pinnableServer, cached remotesessions.ResourceScopes, fromAssociations bool) ([]*gen.RemoteMcpServerClientScopes, error) {
	discover := cached.UseDiscovered
	issuerID := target.server.UserSessionIssuerID.UUID
	rows, err := remotesessionsrepo.New(db).ListRemoteSessionClientsForUserSessionIssuer(ctx, remotesessionsrepo.ListRemoteSessionClientsForUserSessionIssuerParams{
		UserSessionIssuerID: issuerID,
		ProjectID:           conv.ToNullUUID(projectID),
		OrganizationID:      conv.ToPGText(orgID),
		OrganizationWide:    false,
	})
	if err != nil {
		return nil, fmt.Errorf("list outbound session clients: %w", err)
	}
	var owners map[uuid.UUID]bool
	if discover && len(rows) > 0 {
		clientIDs := make([]uuid.UUID, 0, len(rows))
		for _, r := range rows {
			clientIDs = append(clientIDs, r.ClientID)
		}
		owners, err = remotesessions.ResourceOwnersAmong(ctx, db, orgID, clientIDs, target.resourceURL, fromAssociations)
		if err != nil {
			return nil, fmt.Errorf("decide resource ownership: %w", err)
		}
	}
	out := make([]*gen.RemoteMcpServerClientScopes, 0, len(rows))
	for _, r := range rows {
		out = append(out, clientScopeView(remotesessions.ConnectionScopeInputFromClientRow(r), cached, owners[r.ClientID], r.IssuerName.String, r.IssuerUrl))
	}
	return out, nil
}

func clientScopeView(input remotesessions.ConnectionScopeInput, cached remotesessions.ResourceScopes, owns bool, issuerName, issuerURL string) *gen.RemoteMcpServerClientScopes {
	resolved := remotesessions.ClientConnectionScopes(input, cached, owns)
	return &gen.RemoteMcpServerClientScopes{
		ClientID: input.ClientID.String(), IssuerName: conv.PtrEmpty(strings.TrimSpace(issuerName)), IssuerURL: &issuerURL,
		ScopeSource: string(resolved.Source), RequestedScopes: conv.DefaultSlice(resolved.Scopes, []string{}),
		UnadvertisedPinnedScopes: conv.DefaultSlice(resolved.Unadvertised, []string{}),
		PinWouldDecide:           cached.UseDiscovered && owns && len(input.ClientScope) == 0 && len(cached.ChallengeScopes) == 0,
	}
}

// normalizePinnedScopes trims, drops blanks and duplicates (keeping order), and
// rejects anything that is not an RFC 6749 §3.3 scope-token.
func normalizePinnedScopes(raw []string) ([]string, error) {
	out := make([]string, 0, len(raw))
	for _, scope := range raw {
		scope = strings.TrimSpace(scope)
		if scope == "" || slices.Contains(out, scope) {
			continue
		}
		if len(scope) > maxPinnedScopeBytes {
			return nil, fmt.Errorf("scope %.32q… exceeds %d characters", scope, maxPinnedScopeBytes)
		}
		for i := range len(scope) {
			if c := scope[i]; c < 0x21 || c > 0x7e || c == '"' || c == '\\' {
				return nil, fmt.Errorf("scope %q contains a character not allowed in an OAuth scope", scope)
			}
		}
		out = append(out, scope)
		if len(out) > maxPinnedScopes {
			return nil, fmt.Errorf("at most %d scopes can be pinned", maxPinnedScopes)
		}
	}
	return out, nil
}
