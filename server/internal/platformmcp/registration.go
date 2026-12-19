//nolint:exhaustruct_v5 // Generated repository parameter types intentionally use documented zero-value optional fields.
package platformmcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/mcpendpoints"
	mcpendpointsrepo "github.com/speakeasy-api/gram/server/internal/mcpendpoints/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers"
	mcpserversrepo "github.com/speakeasy-api/gram/server/internal/mcpservers/repo"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/remotemcp"
	remotemcprepo "github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionbindings "github.com/speakeasy-api/gram/server/internal/usersessions/bindings"
	"github.com/speakeasy-api/gram/server/internal/usersessions/serverissuer"
)

const (
	operationRegisterCatalogMCP = "register_catalog_mcp"
	receiptStatusPending        = "pending"
	receiptStatusSucceeded      = "succeeded"
	receiptResultRegistered     = "registered"
	// receiptResultAlreadyRegistered completes a request that found the MCP
	// server already fully added, so a replay reports the same outcome.
	receiptResultAlreadyRegistered = "already_registered"
	registrationStatusPending      = "pending"
	registrationStatusRegistered   = "registered"
	receiptLifetime                = 24 * time.Hour
	maxMCPEndpointSlugLength       = 128

	// readableSlugSuffixLength is the length of the random suffix a readable
	// slug gets when the bare one is taken. Five characters from a 35-character
	// set make a repeat collision unlikely while keeping the address short.
	readableSlugSuffixLength = 5

	// readableSlugAttempts is how many readable slugs a registration tries,
	// the bare one included, before it falls back to a random slug.
	readableSlugAttempts = 3

	// fallbackSlugAttempts bounds retries when a shortened fallback suffix
	// collides with an existing platform address or busy lock.
	fallbackSlugAttempts = 5
)

var (
	ErrRegistrationConflict = errors.New("platform mcp registration idempotency conflict")
	ErrRegistrationInvalid  = errors.New("invalid platform mcp registration input")
	ErrTargetIneligible     = errors.New("platform mcp registration target is ineligible")

	// ErrMCPServerNotFound is an mcp_id that names no live MCP server in the
	// named project.
	ErrMCPServerNotFound = errors.New("platform mcp server not found in project")
)

// mcpTargetError refuses an operation on the MCP server an agent named by
// mcp_id, and names that operation so the refusal can say what was refused.
type mcpTargetError struct {
	// err is ErrMCPServerNotFound.
	err error

	// operation is the name of the Platform MCP tool that was refused.
	operation string
}

func (e *mcpTargetError) Error() string { return e.operation + ": " + e.err.Error() }

func (e *mcpTargetError) Unwrap() error { return e.err }

// CatalogRegistrationRequest is the normalized desired state behind one
// register_catalog_mcp call. The caller resolves catalog details before passing
// this value to persistence; display metadata is deliberately not identity.
type CatalogRegistrationRequest struct {
	ProjectSlug       string
	SourceKind        string
	CatalogProvider   string
	CatalogReference  string
	ConfigurationHash string
	IdempotencyKey    string
	InputHash         string
}

type ResolvedProject struct {
	ID   uuid.UUID
	Name string
	Slug string
}

type OperationReceipt struct {
	ID uuid.UUID
	// McpServerID is the MCP server a completed register operation added or
	// found already added to the project.
	McpServerID   uuid.NullUUID
	Status        string
	ResultCode    string
	ResultPayload []byte
	InputHash     string
	ExpiresAt     time.Time
	Replayed      bool
	// AlreadyRegistered is set when this request found the MCP server already
	// fully added to the project, so nothing new was created.
	AlreadyRegistered bool
	// Invalid when the receipt was written by a surface with no OAuth
	// connection. Unwrapping these to a bare uuid.Nil would be read downstream
	// as "connection missing" rather than "no connection applies".
	ConnectionID         uuid.NullUUID
	ConnectionGeneration uuid.NullUUID
}

// RegistrationStore owns the tenant-qualified receipt and desired-state
// persistence boundary. It does not fetch catalog data, call providers, or
// create project components.
type RegistrationStore struct {
	db *pgxpool.Pool

	// icons fetches a new MCP server's logo after it is added, the same way
	// the dashboard does. Nil leaves new servers without a logo.
	icons mcpservers.DefaultServerIconSetter
}

func NewRegistrationStore(db *pgxpool.Pool) (*RegistrationStore, error) {
	if db == nil {
		return nil, ErrRegistrationInvalid
	}
	return &RegistrationStore{db: db, icons: nil}, nil
}

// WithServerIcons fetches and stores a logo for each MCP server this store
// adds, so result cards and the dashboard can show it.
func (s *RegistrationStore) WithServerIcons(icons mcpservers.DefaultServerIconSetter) *RegistrationStore {
	if s != nil {
		s.icons = icons
	}
	return s
}

func (s *RegistrationStore) ResolveProject(ctx context.Context, organizationID, projectSlug string) (ResolvedProject, error) {
	if s == nil || s.db == nil || organizationID == "" || projectSlug == "" {
		return ResolvedProject{}, ErrRegistrationInvalid
	}
	row, err := platformrepo.New(s.db).ResolvePlatformMCPProjectBySlug(ctx, platformrepo.ResolvePlatformMCPProjectBySlugParams{
		OrganizationID: organizationID,
		Slug:           projectSlug,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ResolvedProject{}, ErrRegistrationInvalid
	}
	if err != nil {
		return ResolvedProject{}, fmt.Errorf("resolve platform mcp registration project: %w", err)
	}
	return ResolvedProject{ID: row.ID, Name: row.Name, Slug: row.Slug}, nil
}

// MCPServerForTool resolves the live MCP server an agent names by mcp_id, for
// the tool named by operation. It checks only that the server is live in the
// named project: the caller authorizes the tool's access to it.
func (s *RegistrationStore) MCPServerForTool(ctx context.Context, principal Principal, projectSlug, mcpID, operation string) (ResolvedProject, uuid.UUID, error) {
	if s == nil || s.db == nil {
		return ResolvedProject{}, uuid.Nil, ErrRegistrationUnavailable
	}
	project, err := s.ResolveProject(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return ResolvedProject{}, uuid.Nil, err
	}
	if err := requireLiveConnection(ctx, platformrepo.New(s.db), principal); err != nil {
		return ResolvedProject{}, uuid.Nil, err
	}
	serverID, err := uuid.Parse(strings.TrimSpace(mcpID))
	if err != nil {
		return ResolvedProject{}, uuid.Nil, &mcpTargetError{err: ErrMCPServerNotFound, operation: operation}
	}
	if _, err := mcpserversrepo.New(s.db).GetMCPServerByIDAndProjectID(ctx, mcpserversrepo.GetMCPServerByIDAndProjectIDParams{ID: serverID, ProjectID: project.ID}); errors.Is(err, pgx.ErrNoRows) {
		return ResolvedProject{}, uuid.Nil, &mcpTargetError{err: ErrMCPServerNotFound, operation: operation}
	} else if err != nil {
		return ResolvedProject{}, uuid.Nil, fmt.Errorf("resolve platform mcp server: %w", err)
	}
	return project, serverID, nil
}

// ServerName is the saved name of an MCP server, or fallback when it has none.
func (s *RegistrationStore) ServerName(ctx context.Context, organizationID string, mcpID uuid.UUID, fallback string) (string, error) {
	if s == nil || s.db == nil || mcpID == uuid.Nil {
		return "", ErrRegistrationInvalid
	}
	rows, err := platformrepo.New(s.db).ListPlatformMCPServerNamesByResourceIDs(ctx, platformrepo.ListPlatformMCPServerNamesByResourceIDsParams{OrganizationID: organizationID, ResourceIds: []uuid.UUID{mcpID}})
	if err != nil {
		return "", fmt.Errorf("read platform mcp server name: %w", err)
	}
	for _, row := range rows {
		if row.McpServerID == mcpID && row.Name != "" {
			return row.Name, nil
		}
	}
	return fallback, nil
}

// ServerRemoteURL is the URL an MCP server in the project was saved with, or
// empty when the project has no live remote-backed server with that ID.
func (s *RegistrationStore) ServerRemoteURL(ctx context.Context, organizationID string, projectID, mcpID uuid.UUID) (string, error) {
	if s == nil || s.db == nil || projectID == uuid.Nil || mcpID == uuid.Nil {
		return "", ErrRegistrationInvalid
	}
	rows, err := platformrepo.New(s.db).ListPlatformMCPProjectRemoteServerURLs(ctx, platformrepo.ListPlatformMCPProjectRemoteServerURLsParams{OrganizationID: organizationID, ProjectID: projectID})
	if err != nil {
		return "", fmt.Errorf("read platform mcp server remote url: %w", err)
	}
	for _, row := range rows {
		if row.McpServerID == mcpID {
			return row.RemoteUrl, nil
		}
	}
	return "", nil
}

func (s *RegistrationStore) EligibleCatalogRegistrationTarget(ctx context.Context, organizationID string, project ResolvedProject) (bool, error) {
	if s == nil || s.db == nil || organizationID == "" || project.ID == uuid.Nil || project.Slug == "" {
		return false, ErrTargetIneligible
	}
	eligible, err := platformrepo.New(s.db).IsPlatformMCPCatalogRegistrationTargetEligible(ctx, platformrepo.IsPlatformMCPCatalogRegistrationTargetEligibleParams{
		ProjectID:      project.ID,
		OrganizationID: organizationID,
	})
	if err != nil {
		return false, fmt.Errorf("check platform mcp catalog registration target eligibility: %w", err)
	}
	return eligible, nil
}

// ResolveServerPendingSecretFields projects the persisted secret-header state
// of an MCP server's remote source without reading or decrypting secret
// values. It is used when a server was already added, so the agent is not sent
// back to dashboard setup after the user has already completed it there.
func (s *RegistrationStore) ResolveServerPendingSecretFields(ctx context.Context, principal Principal, project ResolvedProject, mcpServerID uuid.UUID, declared []CatalogConfigurationField) ([]CatalogConfigurationField, error) {
	if s == nil || s.db == nil || mcpServerID == uuid.Nil {
		return nil, ErrRegistrationInvalid
	}
	server, err := lifecycleServer(ctx, platformrepo.New(s.db), principal, project.ID, mcpServerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrRegistrationInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("resolve platform mcp server secret setup state: %w", err)
	}
	if !server.RemoteMcpServerID.Valid {
		return nil, ErrRegistrationInvalid
	}
	headers, err := remotemcprepo.New(s.db).ListServerHeaders(ctx, remotemcprepo.ListServerHeadersParams{
		RemoteMcpServerID: server.RemoteMcpServerID.UUID,
		ProjectID:         project.ID,
	})
	if err != nil {
		return nil, fmt.Errorf("list platform mcp server headers: %w", err)
	}
	configured := make(map[string]bool, len(headers))
	for _, header := range headers {
		configured[strings.ToLower(header.Name)] = header.IsSecret && header.Value.Valid && header.Value.String != ""
	}
	pending := make([]CatalogConfigurationField, 0, len(declared))
	for _, field := range declared {
		if field.Required && field.Secret && !configured[strings.ToLower(field.Name)] {
			pending = append(pending, field)
		}
	}
	return pending, nil
}

// ResolveServerDashboardSetup derives the only dashboard continuation target
// for a fully set-up MCP server. The agent never receives the Remote MCP source
// URL or configuration values.
func (s *RegistrationStore) ResolveServerDashboardSetup(ctx context.Context, principal Principal, project ResolvedProject, mcpServerID uuid.UUID) (RegistrationDashboardSetup, error) {
	if s == nil || s.db == nil || mcpServerID == uuid.Nil {
		return RegistrationDashboardSetup{}, ErrRegistrationInvalid
	}
	server, err := lifecycleServer(ctx, platformrepo.New(s.db), principal, project.ID, mcpServerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return RegistrationDashboardSetup{}, ErrRegistrationInvalid
	}
	if err != nil {
		return RegistrationDashboardSetup{}, fmt.Errorf("resolve platform mcp dashboard setup server: %w", err)
	}
	if !lifecycleServerComplete(server) {
		return RegistrationDashboardSetup{}, ErrRegistrationInvalid
	}
	organization, err := organizationsrepo.New(s.db).GetOrganizationMetadata(ctx, principal.OrganizationID)
	if err != nil {
		return RegistrationDashboardSetup{}, fmt.Errorf("resolve platform mcp dashboard organization: %w", err)
	}
	mcpServerRoute := mcpservers.DashboardRouteParam(server.Slug.String, server.McpServerID)
	if organization.Slug == "" || mcpServerRoute == "" {
		return RegistrationDashboardSetup{}, ErrRegistrationInvalid
	}
	return RegistrationDashboardSetup{OrganizationSlug: organization.Slug, MCPServerRoute: mcpServerRoute, ServerName: server.Name.String}, nil
}

// BeginReceipt atomically establishes the 24-hour idempotency boundary. It
// never adds a server: callers first resolve catalog data outside a
// transaction, then use CompleteRegistration to add or find the MCP server.
func (s *RegistrationStore) BeginReceipt(ctx context.Context, principal Principal, project ResolvedProject, request CatalogRegistrationRequest, now time.Time) (OperationReceipt, error) {
	if s == nil || s.db == nil {
		return OperationReceipt{}, ErrUnavailable
	}
	if err := validateCatalogRegistrationRequest(principal, project, request); err != nil {
		return OperationReceipt{}, err
	}

	connectionID, generation, err := principalConnection(principal)
	if err != nil {
		return OperationReceipt{}, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return OperationReceipt{}, fmt.Errorf("begin platform mcp registration receipt: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := platformrepo.New(tx)
	lock := platformrepo.LockPlatformMCPOperationReceiptParams{
		OrganizationID: principal.OrganizationID,
		SubjectUrn:     userSubjectURN(principal.UserID),
		ProjectID:      project.ID.String(),
		Operation:      operationRegisterCatalogMCP,
		IdempotencyKey: request.IdempotencyKey,
	}
	if err := q.LockPlatformMCPOperationReceipt(ctx, lock); err != nil {
		return OperationReceipt{}, fmt.Errorf("lock platform mcp registration receipt: %w", err)
	}
	// Matched on the real user; SubjectUrn only reaches receipts written
	// before user_id existed, which carry a connection instead.
	receiptLookup := platformrepo.GetPlatformMCPOperationReceiptParams{
		OrganizationID: principal.OrganizationID,
		UserID:         conv.ToPGText(principal.UserID),
		SubjectUrn:     userSubjectURN(principal.UserID),
		ProjectID:      project.ID,
		Operation:      operationRegisterCatalogMCP,
		IdempotencyKey: request.IdempotencyKey,
	}
	if _, err := q.DeleteExpiredPlatformMCPOperationReceipt(ctx, platformrepo.DeleteExpiredPlatformMCPOperationReceiptParams(receiptLookup)); err != nil {
		return OperationReceipt{}, fmt.Errorf("reclaim expired platform mcp registration receipt: %w", err)
	}

	receipt, err := q.GetPlatformMCPOperationReceipt(ctx, receiptLookup)
	switch {
	case err == nil:
		if receipt.InputHash != request.InputHash {
			return OperationReceipt{}, ErrRegistrationConflict
		}
		if err := tx.Commit(ctx); err != nil {
			return OperationReceipt{}, fmt.Errorf("commit platform mcp registration receipt replay: %w", err)
		}
		return operationReceiptFromRow(receipt, true), nil
	case !errors.Is(err, pgx.ErrNoRows):
		return OperationReceipt{}, fmt.Errorf("load platform mcp registration receipt: %w", err)
	}

	receipt, err = q.CreatePlatformMCPOperationReceipt(ctx, platformrepo.CreatePlatformMCPOperationReceiptParams{
		OrganizationID:       principal.OrganizationID,
		ProjectID:            project.ID,
		ConnectionID:         connectionID,
		ConnectionGeneration: generation,
		UserID:               conv.ToPGText(principal.UserID),
		ActingSurface:        conv.ToPGText(string(principal.surface())),
		Operation:            operationRegisterCatalogMCP,
		IdempotencyKey:       request.IdempotencyKey,
		InputHash:            request.InputHash,
		Status:               receiptStatusPending,
		ResultCode:           pgtype.Text{},
		ExpiresAt:            timestamp(now.Add(receiptLifetime)),
	})
	if err != nil {
		return OperationReceipt{}, fmt.Errorf("create platform mcp registration receipt: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return OperationReceipt{}, fmt.Errorf("commit platform mcp registration receipt: %w", err)
	}
	return operationReceiptFromRow(receipt, false), nil
}

// CompleteRegistration adds the local, private component stack for one
// server-validated remote URL, or finds the live MCP server in the project that
// already proxies the same endpoint. It does not call management handlers,
// create plugin rows, or publish packages. Tests use
// CompleteRegistrationWithRemoteURL to build the equivalent empty
// configuration.
func (s *RegistrationStore) CompleteRegistration(ctx context.Context, principal Principal, project ResolvedProject, request CatalogRegistrationRequest, receipt OperationReceipt, configuration resolvedCatalogConfiguration) (OperationReceipt, error) {
	if s == nil || s.db == nil {
		return OperationReceipt{}, ErrUnavailable
	}
	if err := validateCatalogRegistrationRequest(principal, project, request); err != nil || receipt.ID == uuid.Nil || !validRegistrationRemoteURL(configuration.remoteURL) || (request.SourceKind == directRemoteSourceKind && !validDirectRemoteRegistrationURL(configuration.remoteURL)) {
		return OperationReceipt{}, ErrRegistrationInvalid
	}
	endpointKey, ok := catalogEndpointKey(configuration.remoteURL)
	if !ok {
		return OperationReceipt{}, ErrRegistrationInvalid
	}
	if _, _, err := principalConnection(principal); err != nil {
		return OperationReceipt{}, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return OperationReceipt{}, fmt.Errorf("begin platform mcp component convergence: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := platformrepo.New(tx)
	receiptLock := platformrepo.LockPlatformMCPOperationReceiptParams{
		OrganizationID: principal.OrganizationID,
		SubjectUrn:     userSubjectURN(principal.UserID),
		ProjectID:      project.ID.String(),
		Operation:      operationRegisterCatalogMCP,
		IdempotencyKey: request.IdempotencyKey,
	}
	if err := q.LockPlatformMCPOperationReceipt(ctx, receiptLock); err != nil {
		return OperationReceipt{}, fmt.Errorf("lock platform mcp component receipt: %w", err)
	}
	storedReceipt, err := q.GetPlatformMCPOperationReceipt(ctx, platformrepo.GetPlatformMCPOperationReceiptParams{
		OrganizationID: receiptLock.OrganizationID,
		UserID:         conv.ToPGText(principal.UserID),
		SubjectUrn:     receiptLock.SubjectUrn,
		ProjectID:      project.ID,
		Operation:      receiptLock.Operation,
		IdempotencyKey: receiptLock.IdempotencyKey,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return OperationReceipt{}, ErrRegistrationInvalid
		}
		return OperationReceipt{}, fmt.Errorf("load platform mcp component receipt: %w", err)
	}
	if storedReceipt.ID != receipt.ID || storedReceipt.InputHash != request.InputHash {
		return OperationReceipt{}, ErrRegistrationInvalid
	}
	if storedReceipt.Status == receiptStatusSucceeded {
		if err := tx.Commit(ctx); err != nil {
			return OperationReceipt{}, fmt.Errorf("commit platform mcp component replay: %w", err)
		}
		return operationReceiptFromRow(storedReceipt, true), nil
	}
	if storedReceipt.Status != receiptStatusPending {
		return OperationReceipt{}, ErrRegistrationInvalid
	}
	// Components written below include credential headers, which yield typed
	// auth clients. Normal server creation takes this scope before the
	// project row lock, so this does too: the reverse order lets a concurrent
	// creation hold the project row while waiting for the scope.
	if err := authclientbackfill.LockEMAWriterScope(ctx, tx, principal.OrganizationID, []uuid.UUID{project.ID}); err != nil {
		return OperationReceipt{}, fmt.Errorf("lock platform mcp auth client writer scope: %w", err)
	}
	if _, err := q.LockLivePlatformMCPProjectForRegistration(ctx, platformrepo.LockLivePlatformMCPProjectForRegistrationParams{
		ProjectID:      project.ID,
		OrganizationID: principal.OrganizationID,
	}); errors.Is(err, pgx.ErrNoRows) {
		return OperationReceipt{}, ErrTargetIneligible
	} else if err != nil {
		return OperationReceipt{}, fmt.Errorf("lock live platform mcp component project: %w", err)
	}
	// Two concurrent adds of the same endpoint serialize here, so the second
	// finds the first's server rather than adding another.
	if err := q.LockPlatformMCPRemoteURLRegistration(ctx, platformrepo.LockPlatformMCPRemoteURLRegistrationParams{
		OrganizationID: principal.OrganizationID,
		ProjectID:      project.ID.String(),
		EndpointKey:    endpointKey,
	}); err != nil {
		return OperationReceipt{}, fmt.Errorf("lock platform mcp remote url registration: %w", err)
	}
	// The request may have waited on inspection or a lock: recheck that the
	// caller's connection was not revoked or rotated meanwhile.
	if err := requireLiveConnection(ctx, q, principal); err != nil {
		return OperationReceipt{}, err
	}
	eligible, err := q.IsPlatformMCPCatalogRegistrationTargetEligible(ctx, platformrepo.IsPlatformMCPCatalogRegistrationTargetEligibleParams{
		ProjectID:      project.ID,
		OrganizationID: principal.OrganizationID,
	})
	if err != nil {
		return OperationReceipt{}, fmt.Errorf("recheck platform mcp registration target eligibility: %w", err)
	}
	if !eligible {
		return OperationReceipt{}, ErrTargetIneligible
	}

	endpointKeys := []string{endpointKey}
	if submittedKey, ok := catalogEndpointKey(configuration.submittedURL); ok && submittedKey != endpointKey {
		endpointKeys = append(endpointKeys, submittedKey)
	}
	existing, err := liveServerForEndpoint(ctx, q, principal.OrganizationID, project.ID, endpointKeys)
	if err != nil {
		return OperationReceipt{}, err
	}
	resultCode := receiptResultAlreadyRegistered
	var created createdRegistrationComponents
	serverID := existing
	if serverID == uuid.Nil {
		created, err = s.createPrivateRegistrationComponents(ctx, tx, principal.OrganizationID, project, request.SourceKind, configuration)
		if err != nil {
			return OperationReceipt{}, err
		}
		serverID = created.mcpServerID
		resultCode = receiptResultRegistered
	}
	completedReceipt, err := q.CompletePlatformMCPOperationReceipt(ctx, platformrepo.CompletePlatformMCPOperationReceiptParams{
		McpServerID:    uuid.NullUUID{UUID: serverID, Valid: true},
		Status:         receiptStatusSucceeded,
		ResultCode:     optionalText(resultCode),
		ResultPayload:  nil,
		ID:             storedReceipt.ID,
		OrganizationID: principal.OrganizationID,
	})
	if err != nil {
		return OperationReceipt{}, fmt.Errorf("complete platform mcp component receipt: %w", err)
	}
	if existing == uuid.Nil {
		if err := audit.NewLogger().LogMcpServerCreate(ctx, tx, audit.LogMcpServerCreateEvent{
			OrganizationID:   principal.OrganizationID,
			ProjectID:        project.ID,
			Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, principal.UserID),
			ActorDisplayName: nil,
			ActorSlug:        nil,
			McpServerURN:     urn.NewMcpServer(created.mcpServerID),
			McpServerName:    created.name,
			McpServerSlug:    created.slug,
		}); err != nil {
			return OperationReceipt{}, fmt.Errorf("record platform mcp server create audit event: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return OperationReceipt{}, fmt.Errorf("commit platform mcp component convergence: %w", err)
	}
	if existing == uuid.Nil && s.icons != nil {
		// The result card shows the logo, so the fetch finishes before the
		// card is built. It stores the image as a project asset, which needs
		// the project-scoped auth context.
		iconCtx := contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{ActiveOrganizationID: principal.OrganizationID, UserID: principal.UserID, ProjectID: &project.ID})
		s.icons.SetDefaultRemoteServerIcon(iconCtx, project.ID, created.mcpServerID, created.remoteMCPServerID)
	}
	return operationReceiptFromRow(completedReceipt, receipt.Replayed), nil
}

// liveServerForEndpoint is the oldest live MCP server in the project whose
// remote source names one of the endpoints, or uuid.Nil when there is none.
func liveServerForEndpoint(ctx context.Context, q *platformrepo.Queries, organizationID string, projectID uuid.UUID, endpointKeys []string) (uuid.UUID, error) {
	rows, err := q.ListPlatformMCPProjectRemoteServerURLs(ctx, platformrepo.ListPlatformMCPProjectRemoteServerURLsParams{
		OrganizationID: organizationID,
		ProjectID:      projectID,
	})
	if err != nil {
		return uuid.Nil, fmt.Errorf("list platform mcp project remote servers: %w", err)
	}
	for _, row := range rows {
		if key, ok := catalogEndpointKey(row.RemoteUrl); ok && slices.Contains(endpointKeys, key) {
			return row.McpServerID, nil
		}
	}
	return uuid.Nil, nil
}

// createdRegistrationComponents names the private stack one registration
// added.
type createdRegistrationComponents struct {
	remoteMCPServerID uuid.UUID
	mcpServerID       uuid.UUID
	name              string
	slug              string
}

func (s *RegistrationStore) CompleteRegistrationWithRemoteURL(ctx context.Context, principal Principal, project ResolvedProject, request CatalogRegistrationRequest, receipt OperationReceipt, remoteURL string) (OperationReceipt, error) {
	return s.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{remoteURL: remoteURL})
}

func (s *RegistrationStore) createPrivateRegistrationComponents(ctx context.Context, tx pgx.Tx, organizationID string, project ResolvedProject, sourceKind string, configuration resolvedCatalogConfiguration) (createdRegistrationComponents, error) {
	remoteID, err := uuid.NewV7()
	if err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("generate platform mcp remote source id: %w", err)
	}
	suffix, err := newRegistrationComponentSuffix()
	if err != nil {
		return createdRegistrationComponents{}, err
	}
	organization, err := organizationsrepo.New(tx).GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("load platform mcp component organization: %w", err)
	}
	remoteSlug := "platform-mcp-remote-" + suffix
	displayName := configuration.displayName
	if displayName == "" {
		displayName = "MCP Catalogue server"
	}
	var origin remotemcp.CatalogueOrigin
	if configuration.catalogRef != "" && configuration.version != "" {
		origin, err = remotemcp.ResolveCatalogueOrigin(ctx, tx, &configuration.catalogRef, &configuration.version, configuration.remoteURL)
		if err != nil {
			return createdRegistrationComponents{}, fmt.Errorf("resolve platform mcp catalogue origin: %w", err)
		}
	}
	remote, err := remotemcprepo.New(tx).CreateServer(ctx, remotemcprepo.CreateServerParams{
		ID:                remoteID,
		ProjectID:         project.ID,
		Name:              optionalText(displayName + " source"),
		Slug:              optionalText(remoteSlug),
		TransportType:     "streamable-http",
		Url:               configuration.remoteURL,
		RegistrySpecifier: origin.Specifier,
		RegistryVersion:   origin.Version,
	})
	if err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("create platform mcp remote source: %w", err)
	}
	for _, header := range configuration.headers {
		// Secret header values are collected only by the secure dashboard path.
		// Reject a plaintext secret here rather than persisting it through the
		// non-encrypting repository directly. An empty static value is deliberate:
		// it satisfies the database's value-source invariant and remains pending
		// until the dashboard replaces it through the encryption boundary.
		if header.secret && header.value != "" {
			return createdRegistrationComponents{}, ErrCatalogConfigurationRejected
		}
		value := optionalText(header.value)
		if header.secret {
			value = pgtype.Text{Valid: true}
		}
		if _, err := remotemcprepo.New(tx).CreateServerHeader(ctx, remotemcprepo.CreateServerHeaderParams{
			Name:                   header.name,
			Description:            optionalText(header.description),
			IsRequired:             header.required,
			IsSecret:               header.secret,
			Value:                  value,
			ValueFromRequestHeader: pgtype.Text{},
			RemoteMcpServerID:      remote.ID,
			ProjectID:              project.ID,
		}); err != nil {
			return createdRegistrationComponents{}, fmt.Errorf("create platform mcp non-secret configuration header: %w", err)
		}
	}
	// The server signs in through the organization's MCP sign-in, and
	// registration is refused when the organization has none or several.
	// That issuer serves other MCPs, so nothing here may change or remove it.
	defaultID, err := serverissuer.OrganizationDefault(ctx, tx, organizationID)
	if err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("resolve platform mcp default session issuer: %w", err)
	}
	if _, err := usersessionbindings.ValidateAndLock(ctx, tx, defaultID, project.ID, organizationID); err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("lock platform mcp default session issuer: %w", err)
	}
	issuerID := uuid.NullUUID{UUID: defaultID, Valid: true}
	serverID, err := uuid.NewV7()
	if err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("generate platform mcp server id: %w", err)
	}
	serverSlug := "platform-mcp-" + suffix
	endpointSlug := ""
	readableFound := false
	if sourceKind == directRemoteSourceKind {
		readable, found, err := claimReadableRegistrationSlug(ctx, tx, project.ID, organizationID, organization.Slug, displayName)
		if err != nil {
			return createdRegistrationComponents{}, err
		}
		if found {
			serverSlug, endpointSlug, readableFound = readable, organization.Slug+"-"+readable, true
		}
	}
	if !readableFound {
		endpointSlug, err = claimFallbackRegistrationEndpointSlug(ctx, tx, project.ID, organizationID, organization.Slug, suffix)
		if err != nil {
			return createdRegistrationComponents{}, err
		}
	}
	server, err := mcpserversrepo.New(tx).CreateMCPServer(ctx, mcpserversrepo.CreateMCPServerParams{
		ID:                  serverID,
		ProjectID:           project.ID,
		Name:                optionalText(displayName),
		Slug:                optionalText(serverSlug),
		UserSessionIssuerID: issuerID,
		RemoteMcpServerID:   uuid.NullUUID{UUID: remote.ID, Valid: true},
		Visibility:          "private",
	})
	if err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("create platform mcp server: %w", err)
	}
	// The source's credential headers and the new server's reach decide the
	// typed auth clients it offers, recorded here rather than left to the
	// offline backfill.
	if err := authclientbackfill.SyncEMAServers(ctx, tx, organizationID, []uuid.UUID{server.ID}); err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("sync platform mcp server EMA clients: %w", err)
	}
	if err := authclientbackfill.SyncRemoteSource(ctx, tx, organizationID, remote.ID); err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("sync platform mcp source auth clients: %w", err)
	}

	if _, err := mcpendpointsrepo.New(tx).CreateMCPEndpoint(ctx, mcpendpointsrepo.CreateMCPEndpointParams{
		ProjectID:   project.ID,
		McpServerID: uuid.NullUUID{UUID: server.ID, Valid: true},
		Slug:        endpointSlug,
	}); err != nil {
		return createdRegistrationComponents{}, fmt.Errorf("create platform mcp endpoint: %w", err)
	}
	return createdRegistrationComponents{remoteMCPServerID: remote.ID, mcpServerID: server.ID, name: displayName, slug: serverSlug}, nil
}

func validRegistrationRemoteURL(rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	return err == nil && parsed.Scheme == "https" && parsed.Hostname() != "" && parsed.User == nil && parsed.Fragment == "" && !hasUnresolvedRemoteTemplate(rawURL)
}

func platformMCPEndpointSlug(organizationSlug, suffix string) string {
	suffixRunes := []rune("-platform-mcp-endpoint-" + suffix)
	organizationRunes := []rune(organizationSlug)
	return string(organizationRunes[:min(len(organizationRunes), maxMCPEndpointSlugLength-len(suffixRunes))]) + string(suffixRunes)
}

// claimFallbackRegistrationEndpointSlug picks an organization-owned fallback
// platform endpoint slug that stays within maxMCPEndpointSlugLength without
// truncating organizationSlug. Try the standard form first, then shorter
// candidates under the same ownership, locking and availability checks.
func claimFallbackRegistrationEndpointSlug(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, organizationID, organizationSlug, suffix string) (string, error) {
	orgLen := utf8.RuneCountInString(organizationSlug)
	remaining := maxMCPEndpointSlugLength - orgLen - 1
	if remaining < 1 {
		return "", fmt.Errorf("organization slug %q leaves no room for a platform endpoint suffix", organizationSlug)
	}

	standardSuffix := "-platform-mcp-endpoint-" + suffix
	if orgLen+len(standardSuffix) <= maxMCPEndpointSlugLength {
		candidate := organizationSlug + standardSuffix
		claimed, err := tryClaimFallbackEndpointSlug(ctx, tx, projectID, organizationID, organizationSlug, candidate)
		if err != nil {
			return "", err
		}
		if claimed {
			return candidate, nil
		}
	}

	suffixLen := min(len(suffix), remaining)
	if suffixLen == 1 {
		const singleCharCharset = "0123456789abcdefghijklmnopqrstuvwxyz"
		candidates := make([]string, 0, len(singleCharCharset))
		candidates = append(candidates, suffix[:1])
		for i := range len(singleCharCharset) {
			ch := singleCharCharset[i : i+1]
			if ch != suffix[:1] {
				candidates = append(candidates, ch)
			}
		}
		for _, part := range candidates {
			candidate := organizationSlug + "-" + part
			claimed, err := tryClaimFallbackEndpointSlug(ctx, tx, projectID, organizationID, organizationSlug, candidate)
			if err != nil {
				return "", err
			}
			if claimed {
				return candidate, nil
			}
		}
		return "", fmt.Errorf("could not allocate a fallback platform mcp endpoint slug for organization %q", organizationSlug)
	}

	for attempt := range fallbackSlugAttempts {
		part := suffix[:suffixLen]
		if attempt > 0 {
			generated, err := conv.GenerateRandomSlug(suffixLen)
			if err != nil {
				return "", fmt.Errorf("generate fallback platform mcp endpoint suffix: %w", err)
			}
			part = generated
		}
		candidate := organizationSlug + "-" + part
		claimed, err := tryClaimFallbackEndpointSlug(ctx, tx, projectID, organizationID, organizationSlug, candidate)
		if err != nil {
			return "", err
		}
		if claimed {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("could not allocate a fallback platform mcp endpoint slug for organization %q", organizationSlug)
}

func tryClaimFallbackEndpointSlug(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, organizationID, organizationSlug, candidate string) (bool, error) {
	if err := mcpendpoints.ValidateSlugOwnership(ctx, tx, candidate, uuid.NullUUID{}, organizationID, organizationSlug); err != nil {
		if mcpendpoints.IsSlugOwnershipError(err) {
			return false, nil
		}
		return false, fmt.Errorf("validate fallback platform mcp endpoint slug: %w", err)
	}
	locked, err := mcpendpointsrepo.New(tx).TryLockPlatformSlugScope(ctx, candidate)
	if err != nil {
		return false, fmt.Errorf("lock fallback platform mcp endpoint slug: %w", err)
	}
	if !locked {
		return false, nil
	}
	available, err := mcpendpoints.CheckSlugAvailable(ctx, tx, mcpendpoints.SlugAvailabilityCheck{
		ProjectID:                projectID,
		Slug:                     candidate,
		CustomDomainID:           uuid.NullUUID{},
		OrganizationID:           organizationID,
		SkipDomainOwnershipCheck: false,
	})
	if err != nil {
		return false, fmt.Errorf("check fallback platform mcp endpoint slug: %w", err)
	}
	return available, nil
}

// claimReadableRegistrationSlug picks a slug derived from a remote MCP's
// display name, such as "linear", for its MCP server, and claims
// "<organization>-<slug>" as its endpoint address. It tries the bare slug
// first and then a few with a short random suffix. A candidate is used only
// when its address lock is held, the address is free in the unified MCP slug
// namespace, the project has no server with that slug, and the dashboard can
// route to it. found is false when no candidate qualifies, and the caller
// keeps its random slugs.
//
// The lock is taken without waiting: the caller holds the project row lock,
// and an endpoint write elsewhere can hold an address lock while it waits on
// that row. A busy address counts as taken.
func claimReadableRegistrationSlug(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, organizationID, organizationSlug, displayName string) (string, bool, error) {
	prefix := organizationSlug + "-"
	// The database allows 128 characters, but the dashboard's endpoint editor
	// holds a platform address to 40, so a longer one could not be edited
	// there without being shortened first.
	for _, bare := range gatewayAddressSlugs(displayName, len(prefix)) {
		// The dashboard cannot route to a reserved slug such as "catalog".
		if mcpservers.DashboardRouteParam(bare, uuid.Nil) != bare {
			continue
		}
		free, err := readableRegistrationSlugFree(ctx, tx, projectID, organizationID, organizationSlug, bare, prefix+bare)
		if err != nil {
			return "", false, err
		}
		if free {
			return bare, true, nil
		}
	}
	// A suffixed candidate cuts the name shorter so it still fits the address limit.
	bases := gatewayAddressSlugs(displayName, len(prefix)+len("-")+readableSlugSuffixLength)
	if len(bases) == 0 {
		return "", false, nil
	}
	// Each base gets a turn: another organization may own the shorter one as a prefix.
	for attempt := range readableSlugAttempts - 1 {
		suffix, err := conv.GenerateRandomSlug(readableSlugSuffixLength)
		if err != nil {
			return "", false, fmt.Errorf("generate platform mcp slug suffix: %w", err)
		}
		candidate := bases[attempt%len(bases)] + "-" + suffix
		free, err := readableRegistrationSlugFree(ctx, tx, projectID, organizationID, organizationSlug, candidate, prefix+candidate)
		if err != nil {
			return "", false, err
		}
		if free {
			return candidate, true, nil
		}
	}
	return "", false, nil
}

func readableRegistrationSlugFree(ctx context.Context, tx pgx.Tx, projectID uuid.UUID, organizationID, organizationSlug, serverSlug, endpointSlug string) (bool, error) {
	if err := mcpendpoints.ValidateSlugOwnership(ctx, tx, endpointSlug, uuid.NullUUID{}, organizationID, organizationSlug); err != nil {
		if mcpendpoints.IsSlugOwnershipError(err) {
			return false, nil
		}
		return false, fmt.Errorf("validate platform mcp endpoint address: %w", err)
	}
	// The project's server slugs need no address lock: the caller holds the
	// project row lock, which serialises Platform MCP registrations in the
	// project. A dashboard write of the same slug at the same moment makes the
	// server create fail, and a retry with the same key picks another slug.
	_, err := mcpserversrepo.New(tx).GetMCPServerBySlug(ctx, mcpserversrepo.GetMCPServerBySlugParams{Slug: conv.ToPGText(serverSlug), ProjectID: projectID})
	switch {
	case err == nil:
		return false, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return false, fmt.Errorf("check platform mcp server slug: %w", err)
	}
	locked, err := mcpendpointsrepo.New(tx).TryLockPlatformSlugScope(ctx, endpointSlug)
	if err != nil {
		return false, fmt.Errorf("lock platform mcp endpoint address: %w", err)
	}
	if !locked {
		return false, nil
	}
	available, err := mcpendpoints.CheckSlugAvailable(ctx, tx, mcpendpoints.SlugAvailabilityCheck{
		ProjectID:                projectID,
		Slug:                     endpointSlug,
		CustomDomainID:           uuid.NullUUID{},
		OrganizationID:           organizationID,
		SkipDomainOwnershipCheck: false,
	})
	if err != nil {
		return false, fmt.Errorf("check platform mcp endpoint address: %w", err)
	}
	if !available {
		return false, nil
	}
	return true, nil
}

func newRegistrationComponentSuffix() (string, error) {
	value := make([]byte, 8)
	if _, err := rand.Read(value); err != nil {
		return "", fmt.Errorf("generate platform mcp component suffix: %w", err)
	}
	return hex.EncodeToString(value), nil
}

func validateCatalogRegistrationRequest(principal Principal, project ResolvedProject, request CatalogRegistrationRequest) error {
	if principal.UserID == "" || principal.OrganizationID == "" || project.ID == uuid.Nil || project.Slug == "" || request.ProjectSlug == "" || request.ProjectSlug != project.Slug || request.SourceKind == "" || request.CatalogProvider == "" || request.CatalogReference == "" || request.IdempotencyKey == "" || len(request.IdempotencyKey) > 128 || request.InputHash == "" || request.InputHash != catalogRegistrationInputHash(request.ProjectSlug, request.SourceKind, request.CatalogProvider, request.CatalogReference, request.ConfigurationHash) {
		return ErrRegistrationInvalid
	}
	return nil
}

// principalConnection resolves the caller's OAuth connection, if it has one.
// A principal with no connection — the project assistant acts under assistant
// identity — yields two invalid NullUUIDs rather than an error: the row it
// writes is attributed by user and acting surface instead.
func principalConnection(principal Principal) (uuid.NullUUID, uuid.NullUUID, error) {
	if !principal.HasConnection() {
		return uuid.NullUUID{}, uuid.NullUUID{}, nil
	}
	connectionID, generation, err := parseConnection(principal)
	if err != nil {
		return uuid.NullUUID{}, uuid.NullUUID{}, err
	}
	return uuid.NullUUID{UUID: connectionID, Valid: true}, uuid.NullUUID{UUID: generation, Valid: true}, nil
}

// requireLiveConnection refuses a caller acting through an OAuth connection
// unless that connection is theirs, unrevoked, and still on the generation the
// caller presented. A caller with no connection acts under its own identity
// and passes.
func requireLiveConnection(ctx context.Context, q *platformrepo.Queries, principal Principal) error {
	if !principal.HasConnection() {
		return nil
	}
	connectionID, generation, err := parseConnection(principal)
	if err != nil {
		return err
	}
	connection, err := q.GetActivePlatformMCPConnectionByID(ctx, platformrepo.GetActivePlatformMCPConnectionByIDParams{ID: connectionID, OrganizationID: principal.OrganizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("platform mcp connection is no longer active: %w", ErrUnauthorized)
	}
	if err != nil {
		return fmt.Errorf("read platform mcp connection: %w", err)
	}
	if connection.SubjectUrn != userSubjectURN(principal.UserID) || connection.ActiveGeneration != generation {
		return fmt.Errorf("platform mcp connection is no longer active: %w", ErrUnauthorized)
	}
	return nil
}

// connectionPair is a connection pair as the repository takes it, absent for a
// principal that holds no connection.
type connectionPair struct {
	id         uuid.NullUUID
	generation uuid.NullUUID
}

func principalConnectionPair(principal Principal, connectionID, generation uuid.UUID) connectionPair {
	if !principal.HasConnection() {
		return connectionPair{id: uuid.NullUUID{}, generation: uuid.NullUUID{}}
	}
	return connectionPair{
		id:         uuid.NullUUID{UUID: connectionID, Valid: true},
		generation: uuid.NullUUID{UUID: generation, Valid: true},
	}
}

// parseOptionalConnection reads the connection pair of a principal that may not
// have one. A connection-less caller yields the nil pair without an error, so a
// setup it started is identified by its user instead. A caller that claims a
// connection is still held to a complete, parseable pair.
func parseOptionalConnection(principal Principal) (uuid.UUID, uuid.UUID, error) {
	if !principal.HasConnection() {
		if principal.UserID == "" {
			return uuid.Nil, uuid.Nil, fmt.Errorf("parse platform mcp registration connection: %w", ErrUnauthorized)
		}
		return uuid.Nil, uuid.Nil, nil
	}
	return parseConnection(principal)
}

func parseConnection(principal Principal) (uuid.UUID, uuid.UUID, error) {
	connectionID, err := uuid.Parse(principal.ConnectionID)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("parse platform mcp registration connection: %w", err)
	}
	generation, err := uuid.Parse(principal.Generation)
	if err != nil {
		return uuid.Nil, uuid.Nil, fmt.Errorf("parse platform mcp registration generation: %w", err)
	}
	return connectionID, generation, nil
}

func userSubjectURN(userID string) string {
	return urn.NewUserSubject(userID).String()
}

func operationReceiptFromRow(row platformrepo.PlatformMcpOperationReceipt, replayed bool) OperationReceipt {
	return OperationReceipt{
		ID:                   row.ID,
		McpServerID:          row.McpServerID,
		Status:               row.Status,
		ResultCode:           row.ResultCode.String,
		ResultPayload:        slices.Clone(row.ResultPayload),
		InputHash:            row.InputHash,
		ExpiresAt:            row.ExpiresAt.Time,
		Replayed:             replayed,
		AlreadyRegistered:    row.ResultCode.String == receiptResultAlreadyRegistered,
		ConnectionID:         row.ConnectionID,
		ConnectionGeneration: row.ConnectionGeneration,
	}
}

func catalogConfigurationHash(values CatalogConfigurationValues) string {
	if len(values) == 0 {
		return ""
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var payload strings.Builder
	for _, key := range keys {
		payload.WriteString(key)
		payload.WriteByte(0)
		payload.WriteString(values[key])
		payload.WriteByte(0)
	}
	digest := sha256.Sum256([]byte(payload.String()))
	return hex.EncodeToString(digest[:])
}

func catalogRegistrationInputHash(projectSlug, sourceKind, catalogProvider, catalogReference string, configurationHash ...string) string {
	payload := projectSlug + "\x00" + sourceKind + "\x00" + catalogProvider + "\x00" + catalogReference
	if len(configurationHash) > 0 && configurationHash[0] != "" {
		payload += "\x00" + configurationHash[0]
	}
	digest := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(digest[:])
}

// FindReceipt performs an existing-only, real-user scoped lookup. It never
// deletes expired rows or creates a new idempotency boundary.
func (s *RegistrationStore) FindReceipt(ctx context.Context, principal Principal, project ResolvedProject, request CatalogRegistrationRequest, now time.Time) (OperationReceipt, bool, error) {
	if s == nil || s.db == nil {
		return OperationReceipt{}, false, ErrUnavailable
	}
	if err := validateCatalogRegistrationRequest(principal, project, request); err != nil {
		return OperationReceipt{}, false, err
	}
	row, err := platformrepo.New(s.db).GetPlatformMCPOperationReceipt(ctx, platformrepo.GetPlatformMCPOperationReceiptParams{
		OrganizationID: principal.OrganizationID, UserID: conv.ToPGText(principal.UserID), SubjectUrn: userSubjectURN(principal.UserID), ProjectID: project.ID, Operation: operationRegisterCatalogMCP, IdempotencyKey: request.IdempotencyKey,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return OperationReceipt{}, false, nil
	}
	if err != nil {
		return OperationReceipt{}, false, fmt.Errorf("find platform mcp receipt: %w", err)
	}
	if !row.ExpiresAt.Time.After(now) {
		return OperationReceipt{}, false, nil
	}
	if row.InputHash != request.InputHash {
		return OperationReceipt{}, false, ErrRegistrationConflict
	}
	return operationReceiptFromRow(row, true), true, nil
}
