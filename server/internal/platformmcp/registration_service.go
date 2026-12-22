//nolint:exhaustruct_v5,wrapcheck // Service defaults use optional zero values and preserve typed persistence errors.
package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/authz"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

var ErrRegistrationUnavailable = errors.New("platform mcp catalog registration unavailable")

const directRemoteDisplayNameMaxBytes = 256

type CatalogRegistrationGateChecker interface {
	Enabled(ctx context.Context, organizationID, projectSlug string) (bool, error)
	EnabledOrganization(ctx context.Context, organizationID string) (bool, error)
}

type RegistrationPersistence interface {
	FindReceipt(ctx context.Context, principal Principal, project ResolvedProject, request CatalogRegistrationRequest, now time.Time) (OperationReceipt, bool, error)
	ResolveProject(ctx context.Context, organizationID, projectSlug string) (ResolvedProject, error)
	EligibleCatalogRegistrationTarget(ctx context.Context, organizationID string, project ResolvedProject) (bool, error)
	BeginReceipt(ctx context.Context, principal Principal, project ResolvedProject, request CatalogRegistrationRequest, now time.Time) (OperationReceipt, error)
	CompleteRegistration(ctx context.Context, principal Principal, project ResolvedProject, request CatalogRegistrationRequest, receipt OperationReceipt, configuration resolvedCatalogConfiguration) (OperationReceipt, error)
	ResolveServerPendingSecretFields(ctx context.Context, principal Principal, project ResolvedProject, mcpServerID uuid.UUID, declared []CatalogConfigurationField) ([]CatalogConfigurationField, error)
	ResolveServerDashboardSetup(ctx context.Context, principal Principal, project ResolvedProject, mcpServerID uuid.UUID) (RegistrationDashboardSetup, error)
	ServerName(ctx context.Context, organizationID string, mcpID uuid.UUID, fallback string) (string, error)
	ServerRemoteURL(ctx context.Context, organizationID string, projectID, mcpID uuid.UUID) (string, error)
	MCPServerForTool(ctx context.Context, principal Principal, projectSlug, mcpID, operation string) (ResolvedProject, uuid.UUID, error)
	GetProviderReadiness(ctx context.Context, principal Principal, projectID, mcpServerID uuid.UUID) (Readiness, bool, error)
}

type RegisterCatalogMCPInput struct {
	ProjectSlug     string
	ProviderKey     string
	CatalogRef      string
	NonSecretConfig CatalogConfigurationValues
	IdempotencyKey  string
}

type DashboardSetupURLInput struct {
	ProjectSlug string
	MCPID       string
	// NextAction, when set, names the open setup step so the dashboard link
	// can say what is left. Empty links to the settings page without a step.
	NextAction string
}

type RegisterCatalogMCPResult struct {
	Project             ResolvedProject
	ProviderKey         string
	CatalogRef          string
	SetupIntent         string
	Receipt             OperationReceipt
	SecretFieldsPending []CatalogConfigurationField

	// MCPID is the MCP server added or found already added, the ID agents use.
	MCPID string

	// NextAction is the one required setup step left, or nextActionReady.
	NextAction string

	// ServerName is the display name the MCP server was added under.
	ServerName string
}

// RegistrationDashboardSetup is the persisted, server-owned dashboard target
// for a registered Remote MCP source. It deliberately contains no upstream URL,
// OAuth metadata, header value, or other provider material.
type RegistrationDashboardSetup struct {
	OrganizationSlug string
	MCPServerRoute   string

	// ServerName is the MCP server's display name, which may be empty.
	ServerName string
}

// RegistrationService is the handler-facing boundary for one reviewed catalog
// registration. Catalog identity is validated before persistence, and the
// normalized input hash is computed here rather than trusted from an MCP caller.
type RegistrationService struct {
	catalog                    Catalog
	gate                       CatalogRegistrationGateChecker
	store                      RegistrationPersistence
	now                        func() time.Time
	readiness                  *ReadinessService
	dashboardURL               *url.URL
	identityProviderAttachment CatalogIdentityProviderAttachment
	directRemoteInspector      DirectRemoteInspector
	lifecycleMetadata          *LifecycleMetadataService
	lifecycleVisibility        *LifecycleVisibilityService
	clientAdmission            *ClientAdmissionService
	budgets                    OperationBudgets
	telemetry                  LifecycleTelemetry
	logos                      *cardLogos
	cardAuthz                  *authz.Engine
	catalogLogos               *catalogLogos
}

func NewRegistrationService(catalog Catalog, gate CatalogRegistrationGateChecker, store RegistrationPersistence) *RegistrationService {
	return &RegistrationService{
		catalog:   catalog,
		gate:      gate,
		store:     store,
		now:       time.Now,
		readiness: nil,
		telemetry: noopLifecycleTelemetry{},
		budgets: OperationBudgets{
			Catalog:           OperationBudget{Connection: nil, Organization: nil},
			Registration:      OperationBudget{Connection: nil, Organization: nil},
			Handoff:           OperationBudget{Connection: nil, Organization: nil},
			SetupStart:        OperationBudget{Connection: nil, Organization: nil},
			Repair:            OperationBudget{Connection: nil, Organization: nil},
			RiskMutations:     OperationBudget{Connection: nil, Organization: nil},
			LifecycleMetadata: OperationBudget{Connection: nil, Organization: nil},
		},
	}
}

func (s *RegistrationService) WithOperationBudgets(budgets OperationBudgets) *RegistrationService {
	if s != nil {
		s.budgets = budgets
	}
	return s
}

func (s *RegistrationService) WithTelemetry(telemetry LifecycleTelemetry) *RegistrationService {
	if s != nil && telemetry != nil {
		s.telemetry = telemetry
	}
	return s
}

// WithCardLogos lets result cards show the logo stored for an MCP server.
// Without it every card shows the server's first letter.
func (s *RegistrationService) WithCardLogos(logger *slog.Logger, db *pgxpool.Pool, storage assets.BlobStore) *RegistrationService {
	if s != nil && logger != nil && db != nil && storage != nil {
		s.logos = &cardLogos{logger: logger, db: db, storage: storage}
	}
	return s
}

// cardLogo is the stored logo of an MCP server, or empty.
func (s *RegistrationService) cardLogo(ctx context.Context, principal Principal, project ResolvedProject, mcpID string) template.URL {
	if s == nil {
		return ""
	}
	parsedID, err := uuid.Parse(mcpID)
	if err != nil {
		return ""
	}
	return s.logos.serverLogo(ctx, principal.OrganizationID, project.ID, parsedID)
}

// WithCardReadAccess lets catalog result cards show the project servers the
// caller may read. Without it no card shows a server as added.
func (s *RegistrationService) WithCardReadAccess(engine *authz.Engine) *RegistrationService {
	if s == nil {
		return nil
	}
	s.cardAuthz = engine
	return s
}

func (s *RegistrationService) WithReadiness(readiness *ReadinessService) *RegistrationService {
	if s != nil {
		s.readiness = readiness
	}
	return s
}

// WithIdentityProviderAttachment enables confirmed agent-side provider
// attachment using trusted lifecycle persistence and server-owned OAuth calls.
func (s *RegistrationService) WithIdentityProviderAttachment(attachment CatalogIdentityProviderAttachment) *RegistrationService {
	if s != nil {
		s.identityProviderAttachment = attachment
	}
	return s
}

// WithDirectRemoteInspector enables direct user-supplied remote MCP admission.
// The inspector is server-composed because it owns Guardian-backed egress.
func (s *RegistrationService) WithDirectRemoteInspector(inspector DirectRemoteInspector) *RegistrationService {
	if s != nil {
		s.directRemoteInspector = inspector
	}
	return s
}

// WithLifecycleMetadata enables narrow, Platform-owned MCP display-name updates.
// The command is injected from server composition to share the dashboard domain
// implementation without importing mcpservers into Platform MCP.
func (s *RegistrationService) WithLifecycleMetadata(metadata *LifecycleMetadataService) *RegistrationService {
	if s != nil {
		s.lifecycleMetadata = metadata
	}
	return s
}

func (s *RegistrationService) UpdateMCPMetadata(ctx context.Context, principal Principal, input UpdateMCPMetadataInput) (UpdateMCPMetadataResult, error) {
	if s == nil || s.gate == nil || s.lifecycleMetadata == nil || !s.budgets.LifecycleMetadata.valid() {
		return UpdateMCPMetadataResult{}, ErrRegistrationUnavailable
	}
	if err := s.budgets.LifecycleMetadata.Allow(ctx, principal); err != nil {
		return UpdateMCPMetadataResult{}, err
	}
	enabled, err := s.gate.Enabled(ctx, principal.OrganizationID, input.ProjectSlug)
	if err != nil {
		return UpdateMCPMetadataResult{}, fmt.Errorf("check metadata update gate: %w", err)
	}
	if !enabled {
		return UpdateMCPMetadataResult{}, ErrRegistrationUnavailable
	}
	return s.lifecycleMetadata.Update(ctx, principal, input)
}

// WithClientAdmission enables reading and setting the CIMD and DCR client
// admission policies of a registered MCP's session issuer over MCP, which is otherwise
// reachable only from the dashboard's Authentication settings.
func (s *RegistrationService) WithClientAdmission(clientAdmission *ClientAdmissionService) *RegistrationService {
	if s != nil {
		s.clientAdmission = clientAdmission
	}
	return s
}

type clientAdmissionProjectCheck func(context.Context, ...authz.Check) error

func (s *RegistrationService) GetClientAdmission(ctx context.Context, principal Principal, projectSlug, mcpID string, proposedRedirectHosts []string, checkProject clientAdmissionProjectCheck) (ClientAdmission, error) {
	project, parsedID, err := s.clientAdmissionTarget(ctx, principal, projectSlug, mcpID)
	if err != nil {
		return ClientAdmission{}, err
	}
	return s.clientAdmission.Get(ctx, principal, project, parsedID, proposedRedirectHosts, issuerAuthorizer(principal, checkProject))
}

// SetClientAdmission applies a confirmed client admission change. Confirmation is
// enforced at the tool boundary; this path assumes it and only verifies that
// the caller may change the issuer the MCP server signs in through.
func (s *RegistrationService) SetClientAdmission(ctx context.Context, principal Principal, projectSlug, mcpID string, change ClientAdmissionChange, checkProject clientAdmissionProjectCheck) (ClientAdmission, error) {
	project, parsedID, err := s.clientAdmissionTarget(ctx, principal, projectSlug, mcpID)
	if err != nil {
		return ClientAdmission{}, err
	}
	return s.clientAdmission.Set(ctx, principal, project, parsedID, change, issuerAuthorizer(principal, checkProject))
}

// issuerAuthorizer applies the management API's rules for an issuer: a project
// issuer is read with project read and changed with project write; an
// organization-managed issuer is read with organization read and changed with
// organization administration.
// The modes stay readable without it, as they were before redirect hosts.
func issuerAuthorizer(principal Principal, check clientAdmissionProjectCheck) IssuerAuthorizer {
	return func(ctx context.Context, issuer usersessionsrepo.UserSessionIssuer, write bool) (bool, error) {
		if !issuer.ProjectID.Valid {
			organization := authz.Org(authz.OrgIDFrom(principal.OrganizationID))
			if write {
				return clientAdmissionProjectAllowed(ctx, check, organization.Admin())
			}
			return clientAdmissionProjectAllowed(ctx, check, organization.Read())
		}
		project := authz.Project(authz.ProjectIDOf(issuer.ProjectID.UUID))
		if write {
			return clientAdmissionProjectAllowed(ctx, check, project.Write())
		}
		return clientAdmissionProjectAllowed(ctx, check, project.Read())
	}
}

func clientAdmissionProjectAllowed(ctx context.Context, checkProject clientAdmissionProjectCheck, check authz.Check) (bool, error) {
	if checkProject == nil {
		return false, nil
	}
	if err := checkProject(ctx, check); err != nil {
		if isAuthorizationDenied(err) {
			return false, nil
		}
		return false, fmt.Errorf("authorize platform mcp redirect host settings: %w", err)
	}
	return true, nil
}

// clientAdmissionTarget applies the shared preconditions of both admission
// paths: an available deployment, the caller's operation budget, the
// registration gate, and an eligible project.
func (s *RegistrationService) clientAdmissionTarget(ctx context.Context, principal Principal, projectSlug, mcpID string) (ResolvedProject, uuid.UUID, error) {
	if s == nil || s.gate == nil || s.store == nil || !s.clientAdmission.valid() || !s.budgets.LifecycleMetadata.valid() || projectSlug == "" || mcpID == "" {
		return ResolvedProject{}, uuid.Nil, ErrClientAdmissionUnavailable
	}
	parsedID, err := uuid.Parse(mcpID)
	if err != nil {
		return ResolvedProject{}, uuid.Nil, ErrClientAdmissionInvalid
	}
	if err := s.budgets.LifecycleMetadata.Allow(ctx, principal); err != nil {
		return ResolvedProject{}, uuid.Nil, err
	}
	enabled, err := s.gate.Enabled(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return ResolvedProject{}, uuid.Nil, fmt.Errorf("check client admission gate: %w", err)
	}
	if !enabled {
		return ResolvedProject{}, uuid.Nil, ErrRegistrationUnavailable
	}
	project, err := s.store.ResolveProject(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return ResolvedProject{}, uuid.Nil, fmt.Errorf("resolve client admission project: %w", err)
	}
	return project, parsedID, nil
}

func (s *RegistrationService) WithLifecycleVisibility(visibility *LifecycleVisibilityService) *RegistrationService {
	if s != nil {
		s.lifecycleVisibility = visibility
	}
	return s
}

func (s *RegistrationService) DisableMCP(ctx context.Context, principal Principal, input UpdateMCPVisibilityInput) (UpdateMCPVisibilityResult, error) {
	if s == nil || s.lifecycleVisibility == nil {
		return UpdateMCPVisibilityResult{}, ErrRegistrationUnavailable
	}
	return s.lifecycleVisibility.Disable(ctx, principal, input)
}

func (s *RegistrationService) EnableMCP(ctx context.Context, principal Principal, input UpdateMCPVisibilityInput) (UpdateMCPVisibilityResult, error) {
	if s == nil || s.lifecycleVisibility == nil {
		return UpdateMCPVisibilityResult{}, ErrRegistrationUnavailable
	}
	return s.lifecycleVisibility.Enable(ctx, principal, input)
}

// WithDashboardURL supplies the configured dashboard origin used only to build
// trusted same-origin setup links for persisted registrations.
func (s *RegistrationService) WithDashboardURL(dashboardURL *url.URL) *RegistrationService {
	if s != nil && dashboardURL != nil && dashboardURL.Scheme == "https" && dashboardURL.Host != "" && dashboardURL.User == nil {
		dashboardURLCopy := *dashboardURL
		s.dashboardURL = &dashboardURLCopy
	}
	return s
}

// mcpServerIDForTool resolves the live MCP server an agent names by mcp_id, for
// the tool named by operation, and authorizes the caller on it: write tools
// need MCP server write, read tools MCP server read. A server the caller cannot
// read is reported as not found, so its existence does not leak.
func (s *RegistrationService) mcpServerIDForTool(ctx context.Context, principal Principal, projectSlug, mcpID, operation string, write bool) (string, error) {
	if s == nil || s.store == nil || s.cardAuthz == nil {
		return "", ErrRegistrationUnavailable
	}
	project, serverID, err := s.store.MCPServerForTool(ctx, principal, projectSlug, mcpID, operation)
	if err != nil {
		return "", err
	}
	server := authz.MCPServer(authz.MCPServerIDOf(serverID), authz.ProjectIDOf(project.ID))
	if err := s.cardAuthz.Require(ctx, server.Read()); err != nil {
		if isAuthorizationDenied(err) {
			return "", &mcpTargetError{err: ErrMCPServerNotFound, operation: operation}
		}
		return "", fmt.Errorf("authorize platform mcp server read: %w", err)
	}
	if write {
		if err := s.cardAuthz.Require(ctx, server.Write()); err != nil {
			if isAuthorizationDenied(err) {
				return "", ErrForbidden
			}
			return "", fmt.Errorf("authorize platform mcp server write: %w", err)
		}
	}
	return serverID.String(), nil
}

// canReadMCPServer reports whether the caller may read an MCP server.
func (s *RegistrationService) canReadMCPServer(ctx context.Context, project ResolvedProject, mcpServerID uuid.UUID) (bool, error) {
	if s == nil || s.cardAuthz == nil {
		return false, ErrRegistrationUnavailable
	}
	if err := s.cardAuthz.Require(ctx, authz.MCPServer(authz.MCPServerIDOf(mcpServerID), authz.ProjectIDOf(project.ID)).Read()); err != nil {
		if isAuthorizationDenied(err) {
			return false, nil
		}
		return false, fmt.Errorf("authorize platform mcp server read: %w", err)
	}
	return true, nil
}

// DashboardSetupURL returns the existing Remote MCP server Authentication
// settings page for an MCP server backed by a remote source. Callers cannot
// provide an endpoint, source, or credential.
func (s *RegistrationService) DashboardSetupURL(ctx context.Context, principal Principal, input DashboardSetupURLInput) (string, error) {
	if s == nil || s.gate == nil || s.store == nil || s.dashboardURL == nil || input.ProjectSlug == "" || input.MCPID == "" {
		return "", ErrRegistrationUnavailable
	}
	enabled, err := s.gate.Enabled(ctx, principal.OrganizationID, input.ProjectSlug)
	if err != nil {
		return "", fmt.Errorf("check dashboard setup gate: %w", err)
	}
	if !enabled {
		return "", ErrRegistrationUnavailable
	}
	mcpServerID, err := uuid.Parse(input.MCPID)
	if err != nil {
		return "", ErrSetupHandoffInvalid
	}
	project, err := s.store.ResolveProject(ctx, principal.OrganizationID, input.ProjectSlug)
	if err != nil {
		return "", fmt.Errorf("resolve dashboard setup project: %w", err)
	}
	if err := s.requireEligibleTarget(ctx, principal.OrganizationID, project); err != nil {
		return "", err
	}
	return s.dashboardSettingsURL(ctx, principal, project, mcpServerID, input.NextAction)
}

// dashboardSetupStep names the dashboard step a next action leaves open, as
// the settings page's setup query parameter reads it, or "" for none.
func dashboardSetupStep(nextAction string) string {
	switch nextAction {
	case nextActionSecureDashboardSetup:
		return "credentials"
	case nextActionContinueDashboardSetup:
		// An administrator still has to configure the catalog server's OAuth
		// client in the dashboard before anyone can sign in.
		return "oauth-client"
	case nextActionConnectSignIn:
		return "sign-in"
	default:
		return ""
	}
}

func (s *RegistrationService) dashboardSettingsURL(ctx context.Context, principal Principal, project ResolvedProject, mcpServerID uuid.UUID, nextAction string) (string, error) {
	if s == nil || s.store == nil || s.dashboardURL == nil || mcpServerID == uuid.Nil {
		return "", ErrRegistrationUnavailable
	}
	setup, err := s.store.ResolveServerDashboardSetup(ctx, principal, project, mcpServerID)
	if err != nil {
		return "", err
	}
	if setup.OrganizationSlug == "" || setup.MCPServerRoute == "" {
		return "", ErrRegistrationUnavailable
	}
	settings := s.dashboardURL.JoinPath(setup.OrganizationSlug, "projects", project.Slug, "mcp", setup.MCPServerRoute, "settings")
	// Every open step (credentials, OAuth client, sign-in) lives in the
	// Authentication section; the step tells the page which one to explain.
	if step := dashboardSetupStep(nextAction); step != "" {
		settings.RawQuery = url.Values{"setup": {step}}.Encode()
	}
	settings.Fragment = "authentication"
	return settings.String(), nil
}

// DashboardAuthorization is where a user signs in to an MCP server's
// outbound session issuer after it is attached.
type DashboardAuthorization struct {
	// URL is the MCP server's Inspect page, which owns the visible
	// Connect/Authorize action.
	URL string

	// ServerName is the MCP server's display name, which may be empty.
	ServerName string

	// Logo is the MCP server's stored logo for its card, or empty.
	Logo template.URL
}

// DashboardAuthorization returns the Inspect page only after the upstream
// provider is attached.
func (s *RegistrationService) DashboardAuthorization(ctx context.Context, principal Principal, projectSlug, mcpID string) (DashboardAuthorization, error) {
	if s == nil || s.store == nil || s.dashboardURL == nil || projectSlug == "" || mcpID == "" {
		return DashboardAuthorization{}, ErrRegistrationUnavailable
	}
	parsedID, err := uuid.Parse(mcpID)
	if err != nil {
		return DashboardAuthorization{}, ErrSetupHandoffInvalid
	}
	project, err := s.store.ResolveProject(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return DashboardAuthorization{}, fmt.Errorf("resolve authorization setup project: %w", err)
	}
	setup, err := s.store.ResolveServerDashboardSetup(ctx, principal, project, parsedID)
	if err != nil {
		return DashboardAuthorization{}, err
	}
	if setup.OrganizationSlug == "" || setup.MCPServerRoute == "" {
		return DashboardAuthorization{}, ErrRegistrationUnavailable
	}
	return DashboardAuthorization{
		URL:        s.dashboardURL.JoinPath(setup.OrganizationSlug, "projects", project.Slug, "mcp", setup.MCPServerRoute, "inspect").String(),
		ServerName: setup.ServerName,
		Logo:       s.cardLogo(ctx, principal, project, mcpID),
	}, nil
}

// AttachDefaultIdentityProvider attaches the one authorization server advertised by
// an MCP server's Remote MCP source. The caller supplies no provider identity,
// OAuth configuration, client ID, secret, code, or token.
func (s *RegistrationService) AttachDefaultIdentityProvider(ctx context.Context, principal Principal, projectSlug, mcpID string) (CatalogIdentityProviderAttachmentResult, error) {
	if s == nil || s.gate == nil || s.store == nil || s.identityProviderAttachment == nil || !s.budgets.SetupStart.valid() || projectSlug == "" || mcpID == "" {
		return CatalogIdentityProviderAttachmentResult{}, ErrIdentityProviderAttachmentUnavailable
	}
	if err := s.budgets.SetupStart.Allow(ctx, principal); err != nil {
		return CatalogIdentityProviderAttachmentResult{}, err
	}
	parsedID, err := uuid.Parse(mcpID)
	if err != nil {
		return CatalogIdentityProviderAttachmentResult{}, ErrSetupHandoffInvalid
	}
	enabled, err := s.gate.Enabled(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return CatalogIdentityProviderAttachmentResult{}, fmt.Errorf("check authorization-server attachment gate: %w", err)
	}
	if !enabled {
		return CatalogIdentityProviderAttachmentResult{}, ErrRegistrationUnavailable
	}
	project, err := s.store.ResolveProject(ctx, principal.OrganizationID, projectSlug)
	if err != nil {
		return CatalogIdentityProviderAttachmentResult{}, fmt.Errorf("resolve authorization-server attachment project: %w", err)
	}
	if err := s.requireEligibleTarget(ctx, principal.OrganizationID, project); err != nil {
		return CatalogIdentityProviderAttachmentResult{}, err
	}
	return s.identityProviderAttachment.Attach(ctx, principal, project, parsedID)
}

type RegisterRemoteMCPInput struct {
	ProjectSlug    string
	RemoteURL      string
	DisplayName    string
	IdempotencyKey string

	// Force adds a server whose connection check failed. It never admits an
	// invalid URL or an unsafe target.
	Force bool
}

type RegisterRemoteMCPResult struct {
	Project           ResolvedProject
	RemoteURL         string
	Receipt           OperationReceipt
	NextAction        string
	DashboardSetupURL string

	// MCPID is the MCP server added or found already added, the ID agents use.
	MCPID string

	// AutomaticClientRegistration says how an OAuth client is obtained from the
	// server's provider; empty when the server needs no sign-in.
	AutomaticClientRegistration string

	// ServerName is the display name the MCP server was added under.
	ServerName string

	// ConnectivityCategory is why the connection check failed for a server that
	// was added anyway; empty when the check succeeded.
	ConnectivityCategory SetupCategory

	// ConnectivityWarning explains ConnectivityCategory to the user. The two are
	// set together.
	ConnectivityWarning string
}

// RegisterRemoteMCP re-inspects the exact URL before persistence. An inspection
// result from an earlier MCP call is deliberately not trusted as admission
// evidence, and no caller can supply credentials or headers. A URL that is safe
// but does not answer as an MCP server is refused unless the caller sets Force,
// which adds it with a connectivity warning.
func (s *RegistrationService) RegisterRemoteMCP(ctx context.Context, principal Principal, input RegisterRemoteMCPInput) (RegisterRemoteMCPResult, error) {
	if s == nil || s.gate == nil || s.store == nil || s.directRemoteInspector == nil || !s.budgets.Registration.valid() || input.ProjectSlug == "" || input.RemoteURL == "" || input.IdempotencyKey == "" {
		return RegisterRemoteMCPResult{}, ErrRegistrationUnavailable
	}
	if err := s.budgets.Registration.Allow(ctx, principal); err != nil {
		return RegisterRemoteMCPResult{}, err
	}
	enabled, err := s.gate.Enabled(ctx, principal.OrganizationID, input.ProjectSlug)
	if err != nil {
		return RegisterRemoteMCPResult{}, fmt.Errorf("check direct remote registration gate: %w", err)
	}
	if !enabled {
		return RegisterRemoteMCPResult{}, ErrRegistrationUnavailable
	}
	var connectivityCategory SetupCategory
	warning := ""
	inspection, err := s.directRemoteInspector.Inspect(ctx, input.RemoteURL)
	if connectivity, ok := errors.AsType[*DirectRemoteConnectivityError](err); ok && input.Force {
		connectivityCategory = setupCategoryFromError(err)
		warning = connectivity.warning()
		inspection = connectivity.unverifiedInspection()
	} else if err != nil {
		return RegisterRemoteMCPResult{}, err
	}
	if inspection.CanonicalURL == "" || inspection.Transport != "streamable-http" || inspection.Trust != "user_supplied_unreviewed" {
		return RegisterRemoteMCPResult{}, ErrDirectRemoteRejected
	}
	submittedURL, err := canonicalDirectRemoteURL(input.RemoteURL)
	if err != nil {
		return RegisterRemoteMCPResult{}, setupFailure(SetupCategoryInvalidURL, err)
	}
	displayName := strings.TrimSpace(input.DisplayName)
	if len(displayName) > directRemoteDisplayNameMaxBytes || strings.IndexFunc(displayName, isDirectRemoteDisplayNameBreak) >= 0 {
		return RegisterRemoteMCPResult{}, ErrRegistrationInvalid
	}
	project, err := s.store.ResolveProject(ctx, principal.OrganizationID, input.ProjectSlug)
	if err != nil {
		return RegisterRemoteMCPResult{}, fmt.Errorf("resolve direct remote registration project: %w", err)
	}
	if err := s.requireEligibleTarget(ctx, principal.OrganizationID, project); err != nil {
		return RegisterRemoteMCPResult{}, err
	}
	// The idempotency hash covers only what the caller chose: the URL they
	// submitted and their display name, or that URL again when they gave none.
	// The server's own name and the address it redirects to can change between a
	// call and its retry, so neither may change the request's hash.
	requestedName := displayName
	if requestedName == "" {
		requestedName = submittedURL
	}
	if displayName == "" {
		displayName = defaultDirectRemoteDisplayName(inspection)
	}
	configurationHash := catalogConfigurationHash(CatalogConfigurationValues{"name": requestedName})
	request := CatalogRegistrationRequest{
		ProjectSlug:       project.Slug,
		SourceKind:        directRemoteSourceKind,
		CatalogProvider:   directRemoteProviderKey,
		CatalogReference:  submittedURL,
		ConfigurationHash: configurationHash,
		IdempotencyKey:    input.IdempotencyKey,
		InputHash:         catalogRegistrationInputHash(project.Slug, directRemoteSourceKind, directRemoteProviderKey, submittedURL, configurationHash),
	}
	receipt, err := s.store.BeginReceipt(ctx, principal, project, request, s.now())
	if err != nil {
		return RegisterRemoteMCPResult{}, fmt.Errorf("begin direct remote registration receipt: %w", err)
	}
	if receipt.Status == receiptStatusPending {
		receipt, err = s.store.CompleteRegistration(ctx, principal, project, request, receipt, resolvedCatalogConfiguration{remoteURL: inspection.CanonicalURL, submittedURL: submittedURL, displayName: displayName})
		if err != nil {
			return RegisterRemoteMCPResult{}, fmt.Errorf("complete direct remote registration: %w", err)
		}
	}
	mcpID, err := s.registeredServer(ctx, project, receipt)
	if err != nil {
		return RegisterRemoteMCPResult{}, err
	}
	setupURL := ""
	nextAction := nextActionReady
	switch {
	case connectivityCategory != "":
		// The next step is to check the connection again, not to set up
		// sign-in. The settings page is where the URL or sign-in is fixed.
		nextAction = nextActionCheckConnection
		setupURL, err = s.dashboardSettingsURL(ctx, principal, project, mcpID, "")
		if err != nil {
			return RegisterRemoteMCPResult{}, fmt.Errorf("resolve direct remote dashboard settings: %w", err)
		}
	case inspection.RequiresDashboardSetup:
		nextAction = nextActionSecureDashboardSetup
		// Attachment can set up the provider's client automatically, so the
		// only step left is the user's sign-in, which the agent can connect in
		// chat. The dashboard link stays as the fallback.
		if inspection.AttachmentSupported {
			nextAction = nextActionConnectSignIn
		}
		// Only sign-in is a known step here. A remote that needs dashboard
		// setup may want an OAuth client or an API key, and the inspection
		// cannot tell which, so that link names no step.
		linkAction := ""
		if nextAction == nextActionConnectSignIn {
			linkAction = nextAction
		}
		setupURL, err = s.dashboardSettingsURL(ctx, principal, project, mcpID, linkAction)
		if err != nil {
			return RegisterRemoteMCPResult{}, fmt.Errorf("resolve direct remote dashboard setup: %w", err)
		}
	}
	remoteURL := inspection.CanonicalURL
	// Reuse and replay leave the saved server's name and URL unchanged, so
	// report those rather than the ones this request would have given it.
	if receipt.AlreadyRegistered || receipt.Replayed {
		displayName, err = s.store.ServerName(ctx, principal.OrganizationID, mcpID, displayName)
		if err != nil {
			return RegisterRemoteMCPResult{}, fmt.Errorf("resolve direct remote registration server name: %w", err)
		}
		savedURL, err := s.store.ServerRemoteURL(ctx, principal.OrganizationID, project.ID, mcpID)
		if err != nil {
			return RegisterRemoteMCPResult{}, fmt.Errorf("resolve direct remote registration server url: %w", err)
		}
		if savedURL != "" && savedURL != inspection.CanonicalURL {
			remoteURL = savedURL
			// The check passed at the redirect's destination. The server is used
			// through its saved URL, where some redirects are refused, so its
			// own readiness has to be checked.
			if nextAction == nextActionReady {
				nextAction = nextActionStartSetup
			}
		}
	}
	// Without the server's OAuth metadata, how its client is obtained is unknown.
	automaticClientRegistration := ""
	if connectivityCategory == "" {
		automaticClientRegistration = automaticClientRegistrationFromInspection(inspection)
	}
	s.telemetry.Record(ctx, LifecycleEvent{Operation: "direct_remote_registration", Phase: "complete", Outcome: "succeeded", State: ""})
	return RegisterRemoteMCPResult{Project: project, ServerName: displayName, RemoteURL: remoteURL, Receipt: receipt, MCPID: mcpID.String(), NextAction: nextAction, DashboardSetupURL: setupURL, AutomaticClientRegistration: automaticClientRegistration, ConnectivityCategory: connectivityCategory, ConnectivityWarning: warning}, nil
}

func (s *RegistrationService) RegisterCatalogMCP(ctx context.Context, principal Principal, input RegisterCatalogMCPInput) (RegisterCatalogMCPResult, error) {
	if s == nil || s.catalog == nil || s.gate == nil || s.store == nil || !s.budgets.Registration.valid() || input.ProjectSlug == "" || input.ProviderKey == "" || input.CatalogRef == "" || input.IdempotencyKey == "" {
		return RegisterCatalogMCPResult{}, ErrRegistrationUnavailable
	}
	if err := s.budgets.Registration.Allow(ctx, principal); err != nil {
		return RegisterCatalogMCPResult{}, err
	}

	enabled, err := s.gate.Enabled(ctx, principal.OrganizationID, input.ProjectSlug)
	if err != nil {
		return RegisterCatalogMCPResult{}, fmt.Errorf("check catalog registration gate: %w", err)
	}
	if !enabled {
		return RegisterCatalogMCPResult{}, ErrRegistrationUnavailable
	}

	project, err := s.store.ResolveProject(ctx, principal.OrganizationID, input.ProjectSlug)
	if err != nil {
		return RegisterCatalogMCPResult{}, fmt.Errorf("resolve catalog registration project: %w", err)
	}
	if err := s.requireEligibleTarget(ctx, principal.OrganizationID, project); err != nil {
		return RegisterCatalogMCPResult{}, err
	}
	configurationHash := catalogConfigurationHash(input.NonSecretConfig)
	request := CatalogRegistrationRequest{
		ProjectSlug: project.Slug, SourceKind: "catalog", CatalogProvider: input.ProviderKey, CatalogReference: input.CatalogRef,
		ConfigurationHash: configurationHash, IdempotencyKey: input.IdempotencyKey,
		InputHash: catalogRegistrationInputHash(project.Slug, "catalog", input.ProviderKey, input.CatalogRef, configurationHash),
	}
	// Find only: admission must not create or reclaim a receipt to discover prior work.
	receipt, found, err := s.store.FindReceipt(ctx, principal, project, request, s.now())
	if err != nil {
		return RegisterCatalogMCPResult{}, fmt.Errorf("find catalog registration receipt: %w", err)
	}
	inspect := s.catalog.Inspect
	if found {
		inspect = s.inspectCatalogIdentity
	}
	catalog, err := inspect(ctx, input.ProviderKey, input.CatalogRef)
	if err != nil {
		return RegisterCatalogMCPResult{}, fmt.Errorf("inspect registration catalog candidate: %w", err)
	}
	if catalog.ProviderKey != input.ProviderKey || catalog.CatalogRef != input.CatalogRef || catalog.SetupIntent == "" || catalog.Transport != "streamable-http" {
		return RegisterCatalogMCPResult{}, ErrCatalogRejected
	}
	configuration, err := catalog.resolveConfiguration(input.NonSecretConfig)
	if err != nil {
		return RegisterCatalogMCPResult{}, ErrCatalogConfigurationRejected
	}
	configuration.displayName = catalogDisplayName(catalog)
	if !found {
		receipt, err = s.store.BeginReceipt(ctx, principal, project, request, s.now())
		if err != nil {
			return RegisterCatalogMCPResult{}, fmt.Errorf("begin catalog registration receipt: %w", err)
		}
	}
	if receipt.Status == receiptStatusPending {
		receipt, err = s.store.CompleteRegistration(ctx, principal, project, request, receipt, configuration)
		if err != nil {
			return RegisterCatalogMCPResult{}, fmt.Errorf("complete catalog registration: %w", err)
		}
	}
	mcpID, err := s.registeredServer(ctx, project, receipt)
	if err != nil {
		if errors.Is(err, ErrRegistrationUnavailable) {
			s.telemetry.Record(ctx, LifecycleEvent{Operation: "registration", Phase: "complete", Outcome: "unavailable", State: ""})
		}
		return RegisterCatalogMCPResult{}, err
	}
	pendingSecretFields := configuration.pendingSecretFields
	// A replay or a server that was already registered, by this caller or
	// another administrator, may already hold the secrets. Report what is
	// stored, not what this request's configuration would leave unset.
	if (receipt.Replayed || receipt.AlreadyRegistered) && len(pendingSecretFields) > 0 {
		pendingSecretFields, err = s.store.ResolveServerPendingSecretFields(ctx, principal, project, mcpID, configuration.pendingSecretFields)
		if err != nil {
			return RegisterCatalogMCPResult{}, fmt.Errorf("resolve persisted catalog registration secret setup state: %w", err)
		}
	}

	// A server added before may already be signed in to. The stored check is
	// the same evidence get_mcp_readiness reports; it is read, never probed.
	ready := false
	if receipt.AlreadyRegistered && principal.HasConnection() {
		readiness, found, err := s.store.GetProviderReadiness(ctx, principal, project.ID, mcpID)
		if err != nil {
			return RegisterCatalogMCPResult{}, fmt.Errorf("read catalog registration readiness: %w", err)
		}
		ready = found && readiness.Fresh && readiness.State == ReadinessReady
	}

	s.telemetry.Record(ctx, LifecycleEvent{Operation: "registration", Phase: "complete", Outcome: "succeeded", State: ""})
	return RegisterCatalogMCPResult{
		MCPID:               mcpID.String(),
		NextAction:          catalogNextAction(catalog.ProviderKey, catalog.AuthSetup, len(pendingSecretFields) > 0, ready),
		Project:             project,
		ServerName:          configuration.displayName,
		ProviderKey:         catalog.ProviderKey,
		CatalogRef:          catalog.CatalogRef,
		SetupIntent:         catalog.SetupIntent,
		Receipt:             receipt,
		SecretFieldsPending: append([]CatalogConfigurationField(nil), pendingSecretFields...),
	}, nil
}

// registeredServer is the MCP server a completed register operation added or
// found. A server that was already in the project is reported only to a caller
// who may read it; anyone else is told the add conflicts with it.
func (s *RegistrationService) registeredServer(ctx context.Context, project ResolvedProject, receipt OperationReceipt) (uuid.UUID, error) {
	if receipt.Status != receiptStatusSucceeded || !receipt.McpServerID.Valid {
		return uuid.Nil, ErrRegistrationUnavailable
	}
	if !receipt.AlreadyRegistered {
		return receipt.McpServerID.UUID, nil
	}
	readable, err := s.canReadMCPServer(ctx, project, receipt.McpServerID.UUID)
	if err != nil {
		return uuid.Nil, err
	}
	if !readable {
		return uuid.Nil, ErrRegistrationConflict
	}
	return receipt.McpServerID.UUID, nil
}

// catalogNextAction picks the one required setup step left for a catalogue
// registration. Sharing through a plugin is optional, so it is never a step.
func catalogNextAction(providerKey, authSetup string, secretsPending, ready bool) string {
	switch {
	case secretsPending:
		return nextActionSecureDashboardSetup
	case ready:
		return nextActionReady
	case !isBrowserCatalogProviderKey(providerKey):
		return nextActionStartSetup
	}
	switch authSetup {
	case "none":
		return nextActionReady
	case "dcr", "cimd":
		// The OAuth client is set up automatically, so only the user's
		// sign-in is left, and the agent can connect it in chat.
		return nextActionConnectSignIn
	default:
		// "manual" needs an administrator in the dashboard; "unknown" may.
		return nextActionContinueDashboardSetup
	}
}

// isDirectRemoteDisplayNameBreak rejects values that change the structure of a
// rendered line or terminal message. A remote display name crosses dashboard,
// plugin, audit, and MCP surfaces, so accepting only CR/LF is insufficient.
func isDirectRemoteDisplayNameBreak(value rune) bool {
	return unicode.IsControl(value) || value == '\u2028' || value == '\u2029'
}

// defaultDirectRemoteDisplayName names a remote MCP whose caller gave no name:
// the upstream's own server name, then the URL's host name, then the URL.
func defaultDirectRemoteDisplayName(inspection DirectRemoteInspection) string {
	if name := directRemoteServerName(inspection.ServerName); name != "" {
		return name
	}
	if parsed, err := url.Parse(inspection.CanonicalURL); err == nil {
		if host := directRemoteServerName(parsed.Hostname()); host != "" {
			return host
		}
	}
	return inspection.CanonicalURL
}

func catalogDisplayName(catalog CatalogDetails) string {
	if name := strings.TrimSpace(catalog.Name); name != "" {
		return name
	}
	return strings.TrimSpace(catalog.CatalogRef)
}

func (s *RegistrationService) requireEligibleTarget(ctx context.Context, organizationID string, project ResolvedProject) error {
	eligible, err := s.store.EligibleCatalogRegistrationTarget(ctx, organizationID, project)
	if err != nil {
		return fmt.Errorf("check platform mcp catalog registration target eligibility: %w", err)
	}
	if !eligible {
		return ErrTargetIneligible
	}
	return nil
}

// inspectCatalogIdentity is used only after persistence has authorized retained work.
func (s *RegistrationService) inspectCatalogIdentity(ctx context.Context, providerKey, catalogRef string) (CatalogDetails, error) {
	if catalog, ok := s.catalog.(interface {
		InspectIdentity(context.Context, string, string) (CatalogDetails, error)
	}); ok {
		return catalog.InspectIdentity(ctx, providerKey, catalogRef)
	}
	return s.catalog.Inspect(ctx, providerKey, catalogRef)
}
