package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orggateway"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/lifecycle"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// clientAdmissionCustomURLLimit bounds the custom document URLs one read
// returns. An issuer configured by hand holds a handful; the cap exists so a
// tool result stays bounded rather than to page a real collection.
const clientAdmissionCustomURLLimit = 50

var (
	ErrClientAdmissionInvalid     = errors.New("invalid platform mcp client admission request")
	ErrClientAdmissionUnavailable = errors.New("platform mcp client admission unavailable")
	ErrClientAdmissionStaleReview = errors.New("platform mcp redirect host review missing or stale")
	// ErrClientAdmissionNoIssuer refuses an MCP server that signs in through
	// no issuer, so it has no client admission to read or change.
	ErrClientAdmissionNoIssuer = errors.New("platform mcp server has no sign-in issuer")
	// ErrClientAdmissionInventoryIncomplete refuses a redirect host review
	// whose inventory would miss clients that sign in through the issuer.
	ErrClientAdmissionInventoryIncomplete = errors.New("platform mcp redirect host inventory incomplete")
	// ErrClientAdmissionInventoryTooLarge refuses a redirect host review
	// whose complete callback inventory does not fit in a tool result.
	ErrClientAdmissionInventoryTooLarge = errors.New("platform mcp redirect host inventory too large")
)

// ClientAdmission is the client admission state of the issuer one registered
// MCP signs in through. Both modes are always the EFFECTIVE modes: an issuer that
// never had one set reports the resolved default, matching what the dashboard
// shows.
type ClientAdmission struct {
	// Mode is the CIMD admission mode.
	Mode string

	// AllowedModes are the CIMD admission modes a caller may write.
	AllowedModes []string

	// CustomClientURLs are the client ID metadata document URLs the issuer
	// admits on top of the catalog.
	CustomClientURLs []string

	// DynamicClientRegistrationMode is the DCR admission mode.
	DynamicClientRegistrationMode string

	// DynamicClientRegistrationAllowedModes are the DCR admission modes a
	// caller may write.
	DynamicClientRegistrationAllowedModes []string

	// AllowedRedirectHosts is nil when the caller may not read the issuer's
	// redirect policy, which is distinct from an empty, unrestricted list.
	AllowedRedirectHosts      *[]string
	RegisteredRedirectClients *[]RegisteredRedirectClient
	// RegisteredRedirectClientsOmitted says why a read that would carry the
	// inventory leaves it out; empty otherwise.
	RegisteredRedirectClientsOmitted string
	RedirectHostPreview              *RedirectHostPreview

	// Sharing is what else signs in through the same issuer, which every change
	// here also affects. Nil when the caller may not read the issuer.
	Sharing *IssuerSharing
}

// LocksOutNewClients reports that the issuer accepts neither client ID
// metadata documents nor dynamic registration, so no new client can onboard
// without an operator registering it.
func (a ClientAdmission) LocksOutNewClients() bool {
	return admission.Mode(a.Mode) == admission.ModeDisabled && dcr.Mode(a.DynamicClientRegistrationMode) == dcr.ModeDisabled
}

// ClientAdmissionChange is one confirmed change to a registered MCP's client
// admission. An empty mode or a nil host list leaves that setting as it is; at
// least one is set.
type ClientAdmissionChange struct {
	// Mode is the CIMD admission mode to write.
	Mode string

	// DynamicClientRegistrationMode is the DCR admission mode to write.
	DynamicClientRegistrationMode string

	// AllowedRedirectHosts replaces the issuer's redirect host list. Nil
	// leaves it as it is; an empty, non-nil list clears it.
	AllowedRedirectHosts []string

	// RedirectHostReviewToken must match the review of AllowedRedirectHosts
	// that the user confirmed. It is ignored when AllowedRedirectHosts is nil.
	RedirectHostReviewToken string
}

// valid reports whether the change sets at least one setting and every mode
// it sets is writable.
func (c ClientAdmissionChange) valid() bool {
	if c.Mode == "" && c.DynamicClientRegistrationMode == "" && c.AllowedRedirectHosts == nil {
		return false
	}
	if c.Mode != "" && !admission.IsValidMode(c.Mode) {
		return false
	}
	return c.DynamicClientRegistrationMode == "" || dcr.IsValidMode(c.DynamicClientRegistrationMode)
}

// ClientAdmissionService reads and writes the CIMD and DCR admission policies
// of the session issuer a Platform MCP setup server signs in through now. It is the tool-surface
// equivalent of MCP Server -> Settings -> Authentication, and writes the same
// audit event the management API writes for the same change.
//
// Nothing here is connection-scoped: a registration is resolved through the
// connection-tolerant lifecycle lookup, and the write is attributed to the
// caller's real user.
type ClientAdmissionService struct {
	db    *pgxpool.Pool
	audit *audit.Logger

	// The dashboard Inspect client is authorized against its current
	// deployment callbacks, not the ones persisted when it was first
	// registered, so the inventory reports those instead.
	dashboardInspectClientID     string
	dashboardInspectRedirectURIs []string
}

func NewClientAdmissionService(db *pgxpool.Pool, auditLogger *audit.Logger) *ClientAdmissionService {
	return &ClientAdmissionService{db: db, audit: auditLogger, dashboardInspectClientID: "", dashboardInspectRedirectURIs: nil}
}

// WithDashboardInspectClientRedirects configures the built-in Inspect
// registration's effective callbacks, matching the issuer management
// inventory.
func (s *ClientAdmissionService) WithDashboardInspectClientRedirects(clientID string, redirectURIs []string) *ClientAdmissionService {
	s.dashboardInspectClientID = clientID
	s.dashboardInspectRedirectURIs = slices.Clone(redirectURIs)
	return s
}

func (s *ClientAdmissionService) valid() bool {
	return s != nil && s.db != nil && s.audit != nil
}

// IssuerSharing is what else signs in through an issuer besides the MCP server
// the caller named.
type IssuerSharing struct {
	// OtherMCPServers counts the other MCP servers and gateways in the
	// organization attached to the issuer.
	OtherMCPServers int `json:"other_mcp_servers"`

	// OrganizationGateway is set when the organization's gateway, and every
	// project route it serves, signs in through the issuer.
	OrganizationGateway bool `json:"organization_gateway"`
}

// IssuerAuthorizer decides whether the caller may read or change one issuer's
// settings. A project issuer follows its project's permissions; an
// organization-managed issuer is read with organization read and changed with
// organization administration. Every server that signs in through the issuer
// is affected by a change, so the decision is made on the issuer itself, not
// on the server the caller named.
type IssuerAuthorizer func(ctx context.Context, issuer usersessionsrepo.UserSessionIssuer, write bool) (bool, error)

// admissionTarget is one MCP server and the issuer it signs in through now.
type admissionTarget struct {
	registration platformrepo.PlatformMcpCatalogRegistration
	serverID     uuid.UUID
	issuer       usersessionsrepo.UserSessionIssuer

	// sharing is what else signs in through the same issuer.
	sharing IssuerSharing
}

// issuerProjectID is the project an issuer belongs to, or uuid.Nil for an
// organization-managed issuer.
func issuerProjectID(issuer usersessionsrepo.UserSessionIssuer) uuid.UUID {
	if issuer.ProjectID.Valid {
		return issuer.ProjectID.UUID
	}
	return uuid.Nil
}

func (s *ClientAdmissionService) Get(ctx context.Context, principal Principal, project ResolvedProject, registrationID uuid.UUID, proposedRedirectHosts []string, authorize IssuerAuthorizer) (ClientAdmission, error) {
	if !s.valid() || authorize == nil || principal.OrganizationID == "" || principal.UserID == "" || project.ID == uuid.Nil || registrationID == uuid.Nil {
		return ClientAdmission{}, ErrClientAdmissionUnavailable
	}
	hosts, err := oauthwire.NormalizeRedirectHosts(proposedRedirectHosts)
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("%w: %w", ErrClientAdmissionInvalid, err)
	}
	// Read the policy version, attachment and inventory in one snapshot.
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
		DeferrableMode: "", BeginQuery: "", CommitQuery: "",
	})
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("begin platform mcp client admission read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	target, err := s.admissionTarget(ctx, tx, principal, project, registrationID, false)
	if err != nil {
		return ClientAdmission{}, err
	}
	canRead, err := authorize(ctx, target.issuer, false)
	if err != nil {
		return ClientAdmission{}, err
	}
	if !canRead && hosts != nil {
		return ClientAdmission{}, ErrForbidden
	}
	if !canRead {
		// The modes only: custom client URLs, the redirect policy and what
		// else shares the issuer are issuer configuration the caller may not
		// read.
		return clientAdmission(target.issuer, nil, false), nil
	}
	q := usersessionsrepo.New(tx)
	urls, err := s.customClientURLs(ctx, q, project.ID, principal.OrganizationID, target.issuer.ID)
	if err != nil {
		return ClientAdmission{}, err
	}
	result := clientAdmission(target.issuer, urls, true)
	sharing := target.sharing
	result.Sharing = &sharing
	clients, err := s.registeredRedirectClients(ctx, tx, target.issuer.ID, principal.OrganizationID, false)
	if errors.Is(err, ErrClientAdmissionInventoryTooLarge) && hosts == nil {
		// The settings stay readable; only the review needs the inventory.
		result.RegisteredRedirectClientsOmitted = redirectInventoryOmittedTooLarge
		return result, nil
	}
	if errors.Is(err, ErrClientAdmissionInventoryIncomplete) && hosts == nil {
		// A plain read still reports the settings, without an inventory
		// that would miss registrations sign-in serves.
		result.RegisteredRedirectClientsOmitted = redirectInventoryOmittedIncomplete
		return result, nil
	}
	if err != nil {
		return ClientAdmission{}, err
	}
	result.RegisteredRedirectClients = &clients
	if hosts != nil {
		preview, err := previewRedirectHosts(target.issuer, target.serverID, target.sharing, hosts, clients)
		if err != nil {
			return ClientAdmission{}, err
		}
		result.RedirectHostPreview = &preview
	}
	return result, nil
}

// Set writes a confirmed admission change. The caller is responsible for having
// obtained explicit user confirmation: this changes which MCP clients may
// authorize against every server that signs in through the issuer, and either
// mode set to disabled also withdraws that mechanism from the issuer's RFC 8414
// metadata.
func (s *ClientAdmissionService) Set(ctx context.Context, principal Principal, project ResolvedProject, registrationID uuid.UUID, change ClientAdmissionChange, authorize IssuerAuthorizer) (ClientAdmission, error) {
	if !s.valid() || authorize == nil || principal.OrganizationID == "" || principal.UserID == "" || project.ID == uuid.Nil || registrationID == uuid.Nil {
		return ClientAdmission{}, ErrClientAdmissionUnavailable
	}
	// Validated here as well as at the tool boundary: the enum documented on
	// the tool schema only guards a well-behaved client.
	if !change.valid() {
		return ClientAdmission{}, ErrClientAdmissionInvalid
	}

	hosts, err := oauthwire.NormalizeRedirectHosts(change.AllowedRedirectHosts)
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("%w: %w", ErrClientAdmissionInvalid, err)
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("begin platform mcp client admission update: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Hold the server's attachment through commit, taken before the issuer
	// lock as a management update of the server does, so the issuer written
	// and reported is still the one this MCP signs in through when it commits.
	target, err := s.admissionTarget(ctx, tx, principal, project, registrationID, true)
	if err != nil {
		return ClientAdmission{}, err
	}
	canWrite, err := authorize(ctx, target.issuer, true)
	if err != nil {
		return ClientAdmission{}, err
	}
	if !canWrite {
		return ClientAdmission{}, ErrForbidden
	}
	issuerProject := issuerProjectID(target.issuer)
	// Take the lifecycle locks in advisory-then-row order. This serializes with
	// EMA preparation and owner binding; the admission mode does not affect
	// identity-chaining bindings, so changing it is not guarded.
	if err := lifecycle.LockUserIssuer(ctx, tx, principal.OrganizationID, issuerProject, target.issuer.ID); err != nil {
		return ClientAdmission{}, fmt.Errorf("lock platform mcp client admission issuer: %w", err)
	}
	q := usersessionsrepo.New(tx)
	existing, err := s.lockedIssuer(ctx, q, principal.OrganizationID, target.issuer)
	if err != nil {
		return ClientAdmission{}, err
	}
	if hosts != nil {
		// Lock the listed clients so their callbacks match the token checked
		// below until this policy commits.
		clients, err := s.registeredRedirectClients(ctx, tx, existing.ID, principal.OrganizationID, true)
		if err != nil {
			return ClientAdmission{}, err
		}
		token, err := redirectHostReviewTokenFor(existing, target.serverID, target.sharing, hosts, clients)
		if err != nil {
			return ClientAdmission{}, err
		}
		if change.RedirectHostReviewToken != token {
			return ClientAdmission{}, ErrClientAdmissionStaleReview
		}
	}
	updated, err := s.updateIssuer(ctx, q, principal.OrganizationID, existing, change, hosts)
	if err != nil {
		return ClientAdmission{}, err
	}
	if err := s.audit.LogUserSessionIssuerUpdate(ctx, tx, audit.LogUserSessionIssuerUpdateEvent{
		OrganizationID:                  principal.OrganizationID,
		ProjectID:                       issuerProject,
		Actor:                           urn.NewPrincipal(urn.PrincipalTypeUser, principal.UserID),
		ActorDisplayName:                nil,
		ActorSlug:                       nil,
		UserSessionIssuerURN:            urn.NewUserSessionIssuer(updated.ID),
		Slug:                            updated.Slug,
		UserSessionIssuerSnapshotBefore: usersessions.UserSessionIssuerView(existing),
		UserSessionIssuerSnapshotAfter:  usersessions.UserSessionIssuerView(updated),
	}); err != nil {
		return ClientAdmission{}, fmt.Errorf("audit platform mcp client admission: %w", err)
	}
	urls, err := s.customClientURLs(ctx, q, project.ID, principal.OrganizationID, updated.ID)
	if err != nil {
		return ClientAdmission{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ClientAdmission{}, fmt.Errorf("commit platform mcp client admission update: %w", err)
	}
	// A caller allowed to change the issuer may also read its redirect policy.
	result := clientAdmission(updated, urls, true)
	sharing := target.sharing
	result.Sharing = &sharing
	return result, nil
}

// admissionTarget resolves a complete registration the caller may act on and
// the issuer its MCP server signs in through now. A server with no issuer
// attached has no client admission to read or change. lock holds the server's
// attachment until the transaction ends.
func (s *ClientAdmissionService) admissionTarget(ctx context.Context, tx pgx.Tx, principal Principal, project ResolvedProject, registrationID uuid.UUID, lock bool) (admissionTarget, error) {
	platform := platformrepo.New(tx)
	registration, err := lifecycleRegistration(ctx, platform, principal, project.ID, registrationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return admissionTarget{}, ErrRegistrationInvalid
	}
	if err != nil {
		return admissionTarget{}, fmt.Errorf("load platform mcp client admission registration: %w", err)
	}
	if registration.Status != registrationStatusRegistered || !registration.McpServerID.Valid {
		return admissionTarget{}, ErrRegistrationInvalid
	}
	serverID := registration.McpServerID.UUID
	var attached uuid.NullUUID
	if lock {
		attached, err = platform.LockPlatformMCPServerIssuerAttachment(ctx, platformrepo.LockPlatformMCPServerIssuerAttachmentParams{ID: serverID, ProjectID: project.ID})
	} else {
		attached, err = platform.GetPlatformMCPServerIssuerAttachment(ctx, platformrepo.GetPlatformMCPServerIssuerAttachmentParams{ID: serverID, ProjectID: project.ID})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return admissionTarget{}, ErrRegistrationInvalid
	}
	if err != nil {
		return admissionTarget{}, fmt.Errorf("load platform mcp server issuer attachment: %w", err)
	}
	if !attached.Valid {
		return admissionTarget{}, ErrClientAdmissionNoIssuer
	}
	q := usersessionsrepo.New(tx)
	issuer, err := q.GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: attached.UUID, ProjectID: project.ID, OrganizationID: principal.OrganizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return admissionTarget{}, ErrClientAdmissionNoIssuer
	}
	if err != nil {
		return admissionTarget{}, fmt.Errorf("load platform mcp client admission issuer: %w", err)
	}
	servers, err := q.CountOrganizationManagedUserSessionIssuerMCPServers(ctx, usersessionsrepo.CountOrganizationManagedUserSessionIssuerMCPServersParams{
		UserSessionIssuerID: issuer.ID,
		OrganizationID:      principal.OrganizationID,
	})
	if err != nil {
		return admissionTarget{}, fmt.Errorf("count platform mcp client admission issuer servers: %w", err)
	}
	sharing := IssuerSharing{OtherMCPServers: max(int(servers)-1, 0), OrganizationGateway: false}
	if !issuer.ProjectID.Valid {
		// The organization gateway is built at request time, not stored, and
		// signs in through the organization's sole organization issuer.
		organization, err := orgrepo.New(tx).GetOrganizationMetadata(ctx, principal.OrganizationID)
		if err != nil {
			return admissionTarget{}, fmt.Errorf("load platform mcp client admission organization: %w", err)
		}
		gatewayIssuerID, _, err := orggateway.Availability(ctx, tx, organization)
		if err != nil {
			return admissionTarget{}, fmt.Errorf("resolve platform mcp client admission organization gateway: %w", err)
		}
		sharing.OrganizationGateway = gatewayIssuerID == issuer.ID
	}
	return admissionTarget{registration: registration, serverID: serverID, issuer: issuer, sharing: sharing}, nil
}

// lockedIssuer re-reads the issuer under its row lock, from the tier it
// belongs to.
func (s *ClientAdmissionService) lockedIssuer(ctx context.Context, q *usersessionsrepo.Queries, organizationID string, issuer usersessionsrepo.UserSessionIssuer) (usersessionsrepo.UserSessionIssuer, error) {
	var (
		existing usersessionsrepo.UserSessionIssuer
		err      error
	)
	if issuer.ProjectID.Valid {
		existing, err = q.GetProjectUserSessionIssuerByID(ctx, usersessionsrepo.GetProjectUserSessionIssuerByIDParams{ID: issuer.ID, ProjectID: issuer.ProjectID.UUID})
	} else {
		existing, err = q.LockOrganizationUserSessionIssuer(ctx, usersessionsrepo.LockOrganizationUserSessionIssuerParams{ID: issuer.ID, OrganizationID: organizationID})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return usersessionsrepo.UserSessionIssuer{}, ErrClientAdmissionNoIssuer
	}
	if err != nil {
		return usersessionsrepo.UserSessionIssuer{}, fmt.Errorf("load platform mcp client admission issuer: %w", err)
	}
	return existing, nil
}

// updateIssuer writes only the settings the change sets, through the update
// for the issuer's tier.
func (s *ClientAdmissionService) updateIssuer(ctx context.Context, q *usersessionsrepo.Queries, organizationID string, existing usersessionsrepo.UserSessionIssuer, change ClientAdmissionChange, hosts []string) (usersessionsrepo.UserSessionIssuer, error) {
	var (
		updated usersessionsrepo.UserSessionIssuer
		err     error
	)
	if existing.ProjectID.Valid {
		updated, err = q.UpdateUserSessionIssuer(ctx, usersessionsrepo.UpdateUserSessionIssuerParams{
			// Omitted fields keep their stored values.
			Slug:                                   pgtype.Text{String: "", Valid: false},
			AuthnChallengeMode:                     pgtype.Text{String: "", Valid: false},
			SessionDuration:                        pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: false},
			SessionInactivityTimeoutSeconds:        pgtype.Int4{Int32: 0, Valid: false},
			ClientIDMetadataAdmissionMode:          conv.ToPGTextEmpty(change.Mode),
			DynamicClientRegistrationAdmissionMode: conv.ToPGTextEmpty(change.DynamicClientRegistrationMode),
			AllowedRedirectHosts:                   hosts,
			ID:                                     existing.ID,
			ProjectID:                              existing.ProjectID.UUID,
		})
	} else {
		updated, err = q.UpdateOrganizationUserSessionIssuer(ctx, usersessionsrepo.UpdateOrganizationUserSessionIssuerParams{
			// Omitted fields keep their stored values.
			Slug:                                   pgtype.Text{String: "", Valid: false},
			AuthnChallengeMode:                     pgtype.Text{String: "", Valid: false},
			SessionDuration:                        pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: false},
			SessionInactivityTimeoutSeconds:        pgtype.Int4{Int32: 0, Valid: false},
			ClientIDMetadataAdmissionMode:          conv.ToPGTextEmpty(change.Mode),
			AllowedRedirectHosts:                   hosts,
			DynamicClientRegistrationAdmissionMode: conv.ToPGTextEmpty(change.DynamicClientRegistrationMode),
			TrustedRemoteSessionIssuerID:           pgtype.Text{String: "", Valid: false},
			TrustedRemoteSessionClientID:           pgtype.Text{String: "", Valid: false},
			ID:                                     existing.ID,
			OrganizationID:                         organizationID,
		})
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return usersessionsrepo.UserSessionIssuer{}, ErrClientAdmissionNoIssuer
	}
	if err != nil {
		return usersessionsrepo.UserSessionIssuer{}, fmt.Errorf("update platform mcp client admission: %w", err)
	}
	return updated, nil
}

func (s *ClientAdmissionService) customClientURLs(ctx context.Context, q *usersessionsrepo.Queries, projectID uuid.UUID, organizationID string, issuerID uuid.UUID) ([]string, error) {
	rows, err := q.ListUserSessionIssuerCimdClientsByIssuerID(ctx, usersessionsrepo.ListUserSessionIssuerCimdClientsByIssuerIDParams{
		ProjectID:           projectID,
		OrganizationID:      organizationID,
		UserSessionIssuerID: issuerID,
		Cursor:              uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		LimitValue:          clientAdmissionCustomURLLimit,
	})
	if err != nil {
		return nil, fmt.Errorf("list platform mcp client admission custom clients: %w", err)
	}
	urls := make([]string, 0, len(rows))
	for _, row := range rows {
		urls = append(urls, row.ClientIDMetadataUri)
	}
	return urls, nil
}

// clientAdmission is the effective admission state of an issuer row.
func clientAdmission(issuer usersessionsrepo.UserSessionIssuer, urls []string, includeRedirectPolicy bool) ClientAdmission {
	mode, _ := admission.ResolveMode(issuer.ClientIDMetadataAdmissionMode.String, issuer.ClientIDMetadataAdmissionMode.Valid)
	dcrMode, _ := dcr.ResolveMode(issuer.DynamicClientRegistrationAdmissionMode.String, issuer.DynamicClientRegistrationAdmissionMode.Valid)
	allowed := make([]string, 0, len(admission.Modes()))
	for _, value := range admission.Modes() {
		allowed = append(allowed, string(value))
	}
	dcrAllowed := make([]string, 0, len(dcr.Modes()))
	for _, value := range dcr.Modes() {
		dcrAllowed = append(dcrAllowed, string(value))
	}
	var redirectHosts *[]string
	if includeRedirectPolicy {
		hosts := append([]string{}, issuer.AllowedRedirectHosts...)
		redirectHosts = &hosts
	}
	return ClientAdmission{
		Mode:                                  string(mode),
		AllowedModes:                          allowed,
		CustomClientURLs:                      urls,
		DynamicClientRegistrationMode:         string(dcrMode),
		DynamicClientRegistrationAllowedModes: dcrAllowed,
		AllowedRedirectHosts:                  redirectHosts,
		RegisteredRedirectClients:             nil,
		RegisteredRedirectClientsOmitted:      "",
		RedirectHostPreview:                   nil,
		Sharing:                               nil,
	}
}
