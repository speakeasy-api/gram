package remotemcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/Masterminds/semver/v3"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/remote_mcp"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	mcpregistryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/serveraccess"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// catalogueUpgrade is a newer default version of the catalogue entry a
// server is recorded at, and whether the server can move to it in place.
type catalogueUpgrade struct {
	to catalogue.EntryVersion
	// next is the remote an in-place upgrade sets. It is only set when
	// reason is empty.
	next   catalogue.Remote
	reason string
}

func (u catalogueUpgrade) view(currentURL string) *types.RemoteMcpServerUpgrade {
	selfServe := u.reason == ""
	out := &types.RemoteMcpServerUpgrade{
		Version:           u.to.Version,
		URL:               nil,
		SelfServe:         selfServe,
		Reason:            nil,
		ReconnectRequired: false,
	}
	if !selfServe {
		out.Reason = &u.reason
		return out
	}
	out.URL = &u.next.URL
	// Any change to the stored URL counts: sign-in bindings match the exact
	// upstream resource, so even a trailing slash can need a new sign-in.
	out.ReconnectRequired = u.next.URL != currentURL
	return out
}

// upgradeFor finds the upgrade available to a server. ok is false when the
// server recorded no catalogue version, its entry is not in the catalogue or
// is unpublished, or the entry's default version is not newer than the
// recorded one.
func (c versionCatalogue) upgradeFor(server repo.RemoteMcpServer) (upgrade catalogueUpgrade, ok bool, err error) {
	if !server.RegistrySpecifier.Valid || !server.RegistryVersion.Valid {
		return upgrade, false, nil
	}
	i := slices.IndexFunc(c.entries, func(e catalogue.Entry) bool { return e.Name == server.RegistrySpecifier.String })
	if i < 0 || !c.entries[i].Published || !newerVersion(c.entries[i].DefaultVersion, server.RegistryVersion.String) {
		return upgrade, false, nil
	}
	to, err := c.version(c.entries[i].Name, c.entries[i].DefaultVersion)
	if err != nil {
		return upgrade, false, err
	}
	upgrade.to = to
	plan, err := c.plan(to.Name, server.RegistryVersion.String, to.Version)
	if err != nil {
		upgrade.reason = "The new version signs in differently or needs settings for each install, so reinstall this server from the catalogue to use it."
		return upgrade, true, nil
	}
	next, err := plan.destination(installOf(server))
	switch {
	case errors.Is(err, ErrNotOnVersion):
		upgrade.reason = "This server's URL was changed after it was installed, so reinstall it from the catalogue to use the new version."
	case err != nil:
		upgrade.reason = "The new version's endpoint or headers differ from this server's, so reinstall it from the catalogue to use the new version."
	default:
		upgrade.next = next
	}
	return upgrade, true, nil
}

// newerVersion reports whether candidate is a later semantic version than
// current. Both must be strict X.Y.Z versions; anything else is never newer.
func newerVersion(candidate, current string) bool {
	a, err := semver.StrictNewVersion(candidate)
	if err != nil {
		return false
	}
	b, err := semver.StrictNewVersion(current)
	if err != nil {
		return false
	}
	return a.GreaterThan(b)
}

// serverViews builds API views of servers with any catalogue upgrade
// available to them. A catalogue that can't be read only drops the upgrade.
func (s *Service) serverViews(ctx context.Context, logger *slog.Logger, servers ...repo.RemoteMcpServer) []*types.RemoteMcpServer {
	views := make([]*types.RemoteMcpServer, 0, len(servers))
	// Only servers that recorded a catalogue version can have an upgrade.
	recorded := slices.ContainsFunc(servers, func(row repo.RemoteMcpServer) bool { return row.RegistryVersion.Valid })
	var cat versionCatalogue
	var err error
	if recorded {
		cat, err = s.loadVersionCatalogue()
		if err != nil {
			logger.ErrorContext(ctx, "read catalogue for server upgrades", attr.SlogError(err))
		}
	}
	for _, server := range servers {
		view := mv.BuildRemoteMcpServerView(server)
		if view.CatalogueEntry != nil && (err != nil || !cat.servesFromVersion(server)) {
			// The entry picks guided setup, which sends the user's provider
			// credentials to the server's URL. An operator can edit that URL
			// and keep the recorded origin, so the entry is only reported
			// while the URL is still the recorded version's.
			view.CatalogueEntry = nil
		}
		if recorded && err == nil {
			upgrade, ok, upgradeErr := cat.upgradeFor(server)
			if upgradeErr == nil && ok && upgrade.reason != "" {
				ok, upgradeErr = cat.canReinstall(ctx, s.db, upgrade.to.Name)
			}
			if upgradeErr != nil {
				logger.ErrorContext(ctx, "find server upgrade", attr.SlogError(upgradeErr))
			} else if ok {
				view.Upgrade = upgrade.view(server.Url)
			}
		}
		views = append(views, view)
	}
	return views
}

// canReinstall reports whether the catalogue currently offers the named entry
// in this environment. An upgrade that needs a reinstall is only shown while
// it does: an entry missing a required secret is hidden and refused.
func (c versionCatalogue) canReinstall(ctx context.Context, db mcpregistryrepo.DBTX, name string) (bool, error) {
	i := slices.IndexFunc(c.entries, func(e catalogue.Entry) bool { return e.Name == name })
	if i < 0 {
		return false, nil
	}
	missing, err := mcpregistry.MissingRequiredSecrets(ctx, db, c.entries[i].Secrets)
	if err != nil {
		return false, fmt.Errorf("check catalogue secrets: %w", err)
	}
	return len(missing) == 0, nil
}

// servesFromVersion reports whether the server's URL and transport are one of
// the remotes of the catalogue version it records.
func (c versionCatalogue) servesFromVersion(server repo.RemoteMcpServer) bool {
	v, ok, err := catalogue.FindVersion(c.entries, server.RegistrySpecifier.String, server.RegistryVersion.String)
	if err != nil || !ok {
		return false
	}
	key := normalizeRemoteURL(server.Url)
	return key != "" && len(remotesAt(v.Remotes, key, server.TransportType)) > 0
}

func (s *Service) serverView(ctx context.Context, logger *slog.Logger, server repo.RemoteMcpServer) *types.RemoteMcpServer {
	return s.serverViews(ctx, logger, server)[0]
}

// UpgradeServer moves a catalogue install to its entry's default version,
// through the same save as a URL change.
func (s *Service) UpgradeServer(ctx context.Context, payload *gen.UpgradeServerPayload) (*types.RemoteMcpServer, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	logger := s.logger.With(attr.SlogProjectID(authCtx.ProjectID.String()))
	serverID, err := uuid.Parse(payload.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "invalid server id").LogError(ctx, logger)
	}
	backendChecks, err := serveraccess.RemoteBackend(*authCtx.ProjectID, serverID).ManageChecks(ctx, s.db)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check remote mcp server access").LogError(ctx, logger)
	}
	if err := s.authz.Require(ctx, backendChecks...); err != nil {
		return nil, err
	}
	cat, err := s.loadVersionCatalogue()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "read catalogue").LogError(ctx, logger)
	}

	// The target URL is validated before the transaction because validation
	// can resolve DNS; the locked save re-checks it is still the one chosen.
	current, err := repo.New(s.db).GetServerByID(ctx, repo.GetServerByIDParams{ID: serverID, ProjectID: *authCtx.ProjectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, oops.E(oops.CodeNotFound, err, "remote mcp server not found").LogError(ctx, logger)
	}
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get remote mcp server").LogError(ctx, logger)
	}
	planned, err := checkedUpgrade(cat, current, payload.ToVersion)
	switch {
	case errors.Is(err, errUpgradeUnavailable):
		return nil, oops.E(oops.CodeConflict, err, "%s", err.Error()).LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeBadRequest, err, "%s", err.Error()).LogError(ctx, logger)
	}
	if _, err := proxy.ValidateRemoteMCPURL(ctx, s.policy, planned.next.URL); err != nil {
		return nil, oops.E(oops.CodeBadRequest, err, "the new version's URL is not allowed").LogError(ctx, logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin transaction").LogError(ctx, logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	scope := sessionScope(authCtx)
	saved, err := s.saveServerTx(ctx, dbtx, logger, scope, serverID, func(existing repo.RemoteMcpServer) (serverChange, error) {
		locked, err := checkedUpgrade(cat, existing, payload.ToVersion)
		if err != nil || locked.next.URL != planned.next.URL || locked.next.Type != planned.next.Type {
			return serverChange{}, oops.E(oops.CodeConflict, err, "the server changed while upgrading: reload and try again").LogError(ctx, logger)
		}
		origin := CatalogueOrigin{
			Specifier: pgtype.Text{String: locked.to.Name, Valid: true},
			Version:   pgtype.Text{String: locked.to.Version, Valid: true},
		}
		return serverChange{name: existing.Name, transportType: locked.next.Type, url: locked.next.URL, origin: &origin}, nil
	})
	if err != nil {
		return nil, err
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit transaction").LogError(ctx, logger)
	}

	// As in UpdateServer: the refresh records discovery for every server on the
	// URL, so it only runs for whoever manages all of them.
	if s.managesEveryServerOnURL(ctx, logger, *authCtx.ProjectID, saved.after.Url) {
		s.refreshProtectedResourceDisplay(ctx, logger, scope, saved.after.ID, saved.after.Url, saved.claimed)
	}
	return s.serverView(ctx, logger, saved.after), nil
}

// errUpgradeUnavailable is the message for a server with no upgrade to the
// requested version.
var errUpgradeUnavailable = errors.New("this server has no upgrade to that version: reload to see the current one")

// checkedUpgrade returns the in-place upgrade of server to toVersion, or an
// error a caller can show when there is none.
func checkedUpgrade(cat versionCatalogue, server repo.RemoteMcpServer, toVersion string) (catalogueUpgrade, error) {
	upgrade, ok, err := cat.upgradeFor(server)
	switch {
	case err != nil:
		return upgrade, err
	case !ok || upgrade.to.Version != toVersion:
		return upgrade, errUpgradeUnavailable
	case upgrade.reason != "":
		return upgrade, errors.New(upgrade.reason)
	}
	return upgrade, nil
}
