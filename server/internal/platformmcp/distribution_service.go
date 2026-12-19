//nolint:exhaustruct_v5 // Generated repository parameter types intentionally use documented zero-value optional fields.
package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	plugindelivery "github.com/speakeasy-api/gram/server/internal/plugins"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
)

const (
	publicationStatePending        = "pending"
	publicationStateCurrent        = "current"
	publicationStateRepairRequired = "repair_required"
)

var (
	ErrDistributionInvalid                = errors.New("invalid platform mcp distribution input")
	ErrDistributionConflict               = errors.New("platform mcp distribution changed concurrently")
	ErrDistributionMCPDisabled            = errors.New("platform mcp distribution mcp server is disabled")
	ErrDistributionMCPUnnamed             = errors.New("platform mcp distribution mcp server has no name or slug")
	ErrDistributionTargetUnavailable      = errors.New("platform mcp distribution target is unavailable")
	ErrDistributionBlockedPendingApproval = errors.New("platform mcp distribution blocked by Shadow MCP approval enforcement")
	ErrDistributionAdmissionUnavailable   = errors.New("platform mcp distribution admission unavailable")
	ErrDistributionMCPNotFound            = errors.New("platform mcp distribution mcp server not found")
)

// DistributionInput identifies the project selected by its slug, the MCP server
// distributed, and the plugin inside the project that receives it.
type DistributionInput struct {
	// ProjectSlug is the explicit project the distribution acts in.
	ProjectSlug string

	// MCPServerID names the MCP server distributed, by the ID find_mcp reports.
	MCPServerID uuid.UUID

	// Plugin names an exact existing plugin by id, slug, or name. There is no
	// default: a mistyped plugin is refused rather than silently redirected.
	Plugin string
}

// Distribution is what a distribution did, as the tool reports it. Plugin
// membership itself lives only in plugin_servers.
type Distribution struct {
	// AttachmentLive is whether the plugin currently carries the MCP.
	AttachmentLive bool

	// PublicationState is how far the package publication got.
	PublicationState string

	// Plugin is the name of the plugin the caller's target resolved to, echoed
	// so a caller sees where its distribution landed rather than inferring it.
	Plugin string

	// ShadowMCP is the server's standing with the project's Shadow MCP policy
	// after the write, for a user-supplied URL. Nil for reviewed catalogue
	// servers and when no reader is wired.
	ShadowMCP *ShadowMCPStanding

	// MCPServer is the name of the MCP server the distribution acted on, echoed
	// so a caller sees which server it shared rather than inferring it.
	MCPServer string

	// AwaitingManualSync is whether the plugin's change waits for a manual
	// sync: its auto sync is off and its package is not current. Automatic
	// publishes, this flow's included, then keep what it was last published
	// with, so the change reaches people only after someone syncs by hand.
	AwaitingManualSync bool
}

// DistributionTarget is the MCP server a distribution acts on.
type DistributionTarget struct {
	ProjectSlug   string
	MCPServerID   uuid.UUID
	MCPServerName string
}

// ExistingPluginAttacher delegates attachment to the Plugins package. Keeping
// this narrow adapter outside platformmcp avoids an import cycle: the plugin
// publisher already consumes Platform MCP package-admission policy.
type ExistingPluginAttacher func(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext, organizationID string, projectID, pluginID, mcpServerID uuid.UUID, displayName string) (uuid.UUID, bool, error)

// PluginTargetResolver resolves the exact plugin a distribution names. It is
// the same resolution the plugin inventory tools expose, so a target that
// list_plugins shows is a target a distribution can name.
type PluginTargetResolver interface {
	ResolvePlugin(ctx context.Context, principal Principal, projectID uuid.UUID, wanted string) (PluginRef, error)
}

// ManualSyncEvidence reads whether one plugin's change waits for a manual sync
// from its publication evidence, the answer get_plugin reports. known is false
// when that evidence can't be read.
type ManualSyncEvidence interface {
	AwaitingManualSync(ctx context.Context, principal Principal, projectID uuid.UUID, pluginSlug string) (awaiting, known bool)
}

// ProjectPublisher is a post-commit adapter to the existing plugin publisher.
// The caller supplies only bounded identity and intent; no provider values or
// package details cross the Platform MCP boundary.
type ProjectPublisher func(context.Context, uuid.UUID, string, string) error

// DistributionService adds a working MCP server to an existing plugin. Plugin
// membership lives only in plugin_servers; nothing else is recorded.
type DistributionService struct {
	db        *pgxpool.Pool
	audit     *audit.Logger
	attach    ExistingPluginAttacher
	plugins   PluginTargetResolver
	publish   ProjectPublisher
	now       func() time.Time
	admission *admission.Guard
	reads     distributionAdmissionReader
	links     ShadowMCPReviewLinker
	// authorization decides whether the acting user is an organization
	// administrator, whose distribution is recorded as the Shadow MCP approval.
	authorization *authz.Engine
	// syncEvidence decides whether a plugin whose auto sync is off still
	// waits for a manual sync.
	syncEvidence ManualSyncEvidence
}

// WithManualSyncEvidence reports a plugin whose auto sync is off as waiting
// for a manual sync only while its publication evidence says its package is
// not current. Without readable evidence, waiting cannot be confirmed.
func (s *DistributionService) WithManualSyncEvidence(evidence ManualSyncEvidence) *DistributionService {
	if s != nil {
		s.syncEvidence = evidence
	}
	return s
}

// WithAdministratorAuthorization checks the caller's read access to the MCP
// server a distribution names, and lets a distribution by an organization
// administrator stand as the Shadow MCP approval for its audience. Without it,
// every distribution is refused.
func (s *DistributionService) WithAdministratorAuthorization(engine *authz.Engine) *DistributionService {
	if s != nil {
		s.authorization = engine
	}
	return s
}

func NewDistributionService(db *pgxpool.Pool, auditLogger *audit.Logger, attach ExistingPluginAttacher, publish ProjectPublisher, plugins PluginTargetResolver) *DistributionService {
	if auditLogger == nil {
		auditLogger = audit.NewLogger()
	}
	return &DistributionService{db: db, audit: auditLogger, attach: attach, publish: publish, plugins: plugins, now: time.Now}
}

func (s *DistributionService) WithDistributionAdmission(guard *admission.Guard) *DistributionService {
	if s != nil {
		s.admission = guard
	}
	return s
}

// WithShadowMCPStanding lets a committed distribution report where the server
// now stands with the project's Shadow MCP policy, and where to see it.
func (s *DistributionService) WithShadowMCPStanding(reads distributionAdmissionReader, links ShadowMCPReviewLinker) *DistributionService {
	if s != nil {
		s.reads = reads
		s.links = links
	}
	return s
}

// withPublicationEvidence keeps an automatic publish's success separate from
// delivery of a paused plugin's changes. Unknown evidence cannot establish
// either delivery or a manual-sync requirement, but must retain a known
// publication failure rather than hiding the need for repair.
func (s *DistributionService) withPublicationEvidence(ctx context.Context, principal Principal, projectID, pluginID uuid.UUID, distribution Distribution) Distribution {
	plugin, err := pluginsrepo.New(s.db).GetPlugin(ctx, pluginsrepo.GetPluginParams{ID: pluginID, OrganizationID: principal.OrganizationID, ProjectID: projectID})
	known := err == nil && plugindelivery.PluginAutoSyncEnabled(plugin.AutoSyncEnabled)
	awaiting := false
	if err == nil && !known && s.syncEvidence != nil {
		awaiting, known = s.syncEvidence.AwaitingManualSync(ctx, principal, projectID, plugin.Slug)
	}
	distribution.AwaitingManualSync = known && awaiting
	if !known && distribution.PublicationState == publicationStateCurrent {
		distribution.PublicationState = publicationStatePending
	}
	return distribution
}

// Target resolves the MCP server a distribution would act on without writing
// anything, so a caller can check that exact server's readiness first.
func (s *DistributionService) Target(ctx context.Context, principal Principal, projectSlug string, mcpServerID uuid.UUID) (DistributionTarget, error) {
	if s == nil || s.db == nil || projectSlug == "" {
		return DistributionTarget{}, ErrDistributionInvalid
	}
	target, err := s.distributionTarget(ctx, repo.New(s.db), principal, projectSlug, mcpServerID)
	if err != nil {
		return DistributionTarget{}, err
	}
	return DistributionTarget{ProjectSlug: target.ProjectSlug, MCPServerID: target.McpServerID, MCPServerName: target.McpServerName}, nil
}

func (s *DistributionService) Distribute(ctx context.Context, principal Principal, input DistributionInput) (Distribution, error) {
	if s == nil || s.db == nil || s.audit == nil || s.attach == nil || input.ProjectSlug == "" || input.MCPServerID == uuid.Nil {
		return Distribution{}, ErrDistributionInvalid
	}

	// Distribution acts through the caller's own Platform MCP connection.
	if _, _, err := parseConnection(principal); err != nil {
		return Distribution{}, ErrDistributionInvalid
	}
	ctx, err := s.administratorWriteContext(ctx, principal)
	if err != nil {
		return Distribution{}, err
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Distribution{}, fmt.Errorf("begin platform mcp distribution: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	q := repo.New(tx)
	target, err := s.distributionTarget(ctx, q, principal, input.ProjectSlug, input.MCPServerID)
	if err != nil {
		return Distribution{}, err
	}
	if err := admission.LockProject(ctx, tx, target.ProjectID); err != nil {
		return Distribution{}, fmt.Errorf("lock platform mcp distribution admission: %w", err)
	}
	// Read the server again under the lock, which a dashboard disable also
	// takes, so the disabled check sees a disable that committed meanwhile.
	target, err = s.distributionTarget(ctx, q, principal, input.ProjectSlug, input.MCPServerID)
	if err != nil {
		return Distribution{}, err
	}
	// Packages leave out a disabled server, so nobody the plugin reaches would
	// get it: refuse rather than report a delivery that cannot happen.
	if target.McpServerDisabled {
		return Distribution{}, ErrDistributionMCPDisabled
	}
	// The plugin membership takes the server's own name, which generated
	// packages show in each client. There is nothing to call an unnamed server.
	if target.McpServerName == "" {
		return Distribution{}, ErrDistributionMCPUnnamed
	}
	plugin, err := s.resolvePlugin(ctx, tx, principal, target.ProjectID, input.Plugin)
	if err != nil {
		return Distribution{}, err
	}
	remoteURL, err := s.requireDistributionAdmission(ctx, tx, q, principal, target, plugin.ID)
	if err != nil {
		return Distribution{}, err
	}

	// Already a member is success: the membership is what was asked for, and
	// it is the same whoever added it, so a repeat call retries a failed
	// publish.
	_, err = pluginsrepo.New(tx).GetPluginServerByBackend(ctx, pluginsrepo.GetPluginServerByBackendParams{
		PluginID:       plugin.ID,
		ProjectID:      target.ProjectID,
		OrganizationID: principal.OrganizationID,
		McpServerID:    uuid.NullUUID{UUID: target.McpServerID, Valid: true},
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		pluginServerID, attached, err := s.attach(ctx, tx, distributionAuthContext(principal), principal.OrganizationID, target.ProjectID, plugin.ID, target.McpServerID, target.McpServerName)
		if err != nil {
			return Distribution{}, fmt.Errorf("attach platform mcp to existing plugin: %w", err)
		}
		if !attached || pluginServerID == uuid.Nil {
			return Distribution{}, ErrDistributionConflict
		}
	case err != nil:
		return Distribution{}, fmt.Errorf("get live platform mcp plugin attachment: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Distribution{}, fmt.Errorf("commit platform mcp distribution: %w", err)
	}

	// Publishing performs external I/O, so it runs after the commit. It skips
	// an unchanged package, so a repeat call only retries a publish that failed.
	publicationState := publicationStateRepairRequired
	if s.publish != nil && s.publish(ctx, target.ProjectID, principal.UserID, "Distribute Platform MCP to "+plugin.Name+" plugin") == nil {
		publicationState = publicationStateCurrent
	}
	distribution := s.withPublicationEvidence(ctx, principal, target.ProjectID, plugin.ID, Distribution{AttachmentLive: true, PublicationState: publicationState, Plugin: plugin.Name, MCPServer: target.McpServerName})
	distribution.ShadowMCP = shadowMCPStanding(ctx, s.reads, s.links, principal, ResolvedProject{ID: target.ProjectID, Name: target.ProjectName, Slug: target.ProjectSlug}, plugin.ID, remoteURL)
	return distribution, nil
}

// distributionTarget resolves the MCP server a distribution names in the
// named project and authorizes the caller to read it. A server the caller
// cannot read is reported as not found, so its existence does not leak.
func (s *DistributionService) distributionTarget(ctx context.Context, q *repo.Queries, principal Principal, projectSlug string, mcpServerID uuid.UUID) (repo.GetPlatformMCPDistributionTargetByServerRow, error) {
	if mcpServerID == uuid.Nil {
		return repo.GetPlatformMCPDistributionTargetByServerRow{}, ErrDistributionMCPNotFound
	}
	target, err := q.GetPlatformMCPDistributionTargetByServer(ctx, repo.GetPlatformMCPDistributionTargetByServerParams{
		OrganizationID: principal.OrganizationID,
		ProjectSlug:    projectSlug,
		McpServerID:    mcpServerID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return repo.GetPlatformMCPDistributionTargetByServerRow{}, ErrDistributionMCPNotFound
	}
	if err != nil {
		return repo.GetPlatformMCPDistributionTargetByServerRow{}, fmt.Errorf("resolve platform mcp distribution target server: %w", err)
	}
	if s.authorization == nil {
		return repo.GetPlatformMCPDistributionTargetByServerRow{}, ErrDistributionInvalid
	}
	if err := s.authorization.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(target.McpServerID), authz.ProjectIDOf(target.ProjectID)).Read()); err != nil {
		if isAuthorizationDenied(err) {
			return repo.GetPlatformMCPDistributionTargetByServerRow{}, ErrDistributionMCPNotFound
		}
		return repo.GetPlatformMCPDistributionTargetByServerRow{}, fmt.Errorf("authorize platform mcp distribution target read: %w", err)
	}
	return target, nil
}

// requireDistributionAdmission is the Shadow MCP enforcement chokepoint for a
// server backed by a remote MCP source, however it was added. It runs before
// readiness because an open server can be fresh-ready anonymously, which is
// insufficient to override an organization's enabled Shadow MCP block policy.
// A server with no remote backend is out of scope and returns an empty URL.
// An organization administrator is not refused: the guard records their write
// as the approval for the plugin's audience. Anyone else is refused under
// ErrDistributionBlockedPendingApproval, wrapping the guard's
// *admission.ApprovalRequiredError that names the URL.
func (s *DistributionService) requireDistributionAdmission(ctx context.Context, tx pgx.Tx, q *repo.Queries, principal Principal, target repo.GetPlatformMCPDistributionTargetByServerRow, pluginID uuid.UUID) (string, error) {
	if _, err := lifecycleServer(ctx, q, principal, target.ProjectID, target.McpServerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrDistributionInvalid
		}
		return "", fmt.Errorf("resolve distribution server: %w", err)
	}
	remoteURL, scoped, err := admission.RemoteTarget(ctx, tx, principal.OrganizationID, target.ProjectID, target.McpServerID)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrDistributionAdmissionUnavailable, err)
	}
	if !scoped {
		return "", nil
	}
	if s.admission == nil || remoteURL == "" {
		return "", ErrDistributionAdmissionUnavailable
	}
	if err := s.admission.CheckAttachment(ctx, tx, principal.OrganizationID, target.ProjectID, pluginID, target.McpServerID); err != nil {
		if errors.Is(err, admission.ErrApprovalRequired) {
			return "", fmt.Errorf("%w: %w", ErrDistributionBlockedPendingApproval, err)
		}
		return "", fmt.Errorf("%w: %w", ErrDistributionAdmissionUnavailable, err)
	}
	return remoteURL, nil
}

func distributionAuthContext(principal Principal) *contextvalues.AuthContext {
	return &contextvalues.AuthContext{
		ActiveOrganizationID: principal.OrganizationID,
		UserID:               principal.UserID,
		Email:                nil,
	}
}

// administratorWriteContext marks the write as an organization
// administrator's when the authorization engine says the acting user holds
// org:admin here, so the admission guard records it as the Shadow MCP
// approval. Nothing is assumed from the surface: a managed assistant, a
// member, or a request without an acting user is left unmarked and refused
// as before. A failure to evaluate fails the write closed.
func (s *DistributionService) administratorWriteContext(ctx context.Context, principal Principal) (context.Context, error) {
	ctx, err := admission.AdministratorWriteContext(ctx, s.authorization, principal.OrganizationID)
	if err != nil {
		return ctx, fmt.Errorf("%w: %w", ErrDistributionAdmissionUnavailable, err)
	}
	return ctx, nil
}

// resolvePlugin resolves the exact plugin a distribution names, by the same
// resolver the plugin inventory tools use, and locks it against concurrent
// deletion. There is no default plugin.
func (s *DistributionService) resolvePlugin(ctx context.Context, tx pgx.Tx, principal Principal, projectID uuid.UUID, wanted string) (PluginRef, error) {
	if strings.TrimSpace(wanted) == "" {
		return PluginRef{}, ErrPluginNotFound
	}
	if s.plugins == nil {
		return PluginRef{}, ErrDistributionInvalid
	}
	target, err := s.plugins.ResolvePlugin(ctx, principal, projectID, wanted)
	if err != nil {
		// Returned unwrapped so its typed refusal — not_found or
		// ambiguous_target — survives to the tool result.
		return PluginRef{}, err //nolint:wrapcheck // typed refusal is the contract
	}
	locked, err := repo.New(tx).GetPlatformMCPPluginForUpdate(ctx, repo.GetPlatformMCPPluginForUpdateParams{
		OrganizationID: principal.OrganizationID,
		ProjectID:      projectID,
		PluginID:       target.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return PluginRef{}, ErrPluginNotFound
	}
	if err != nil {
		return PluginRef{}, fmt.Errorf("lock platform mcp distribution plugin: %w", err)
	}
	return PluginRef{ID: locked.ID, Name: locked.Name, Slug: locked.Slug, IsDefault: target.IsDefault}, nil
}
