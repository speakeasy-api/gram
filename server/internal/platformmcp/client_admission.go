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
	ErrClientAdmissionInvalid      = errors.New("invalid platform mcp client admission request")
	ErrClientAdmissionUnavailable  = errors.New("platform mcp client admission unavailable")
	ErrClientAdmissionStaleReview  = errors.New("platform mcp redirect host review missing or stale")
	ErrClientAdmissionSharedIssuer = errors.New("platform mcp redirect hosts require a dedicated project issuer")
	// ErrClientAdmissionInventoryTooLarge refuses a redirect host review
	// whose complete callback inventory does not fit in a tool result.
	ErrClientAdmissionInventoryTooLarge = errors.New("platform mcp redirect host inventory too large")
)

// ClientAdmission is the client admission state of one registered MCP's
// session issuer. Both modes are always the EFFECTIVE modes: an issuer that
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
// of the session issuer a Platform MCP registration owns. It is the tool-surface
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

func (s *ClientAdmissionService) Get(ctx context.Context, principal Principal, project ResolvedProject, registrationID uuid.UUID, proposedRedirectHosts []string, includeRedirectInventory bool) (ClientAdmission, error) {
	if !s.valid() || principal.OrganizationID == "" || principal.UserID == "" || project.ID == uuid.Nil || registrationID == uuid.Nil {
		return ClientAdmission{}, ErrClientAdmissionUnavailable
	}
	hosts, err := oauthwire.NormalizeRedirectHosts(proposedRedirectHosts)
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("%w: %w", ErrClientAdmissionInvalid, err)
	}
	// Read the policy version, attachment scope and inventory in one snapshot.
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{
		IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly,
		DeferrableMode: "", BeginQuery: "", CommitQuery: "",
	})
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("begin platform mcp client admission read: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	registration, err := s.admissionRegistration(ctx, tx, principal, project, registrationID)
	if err != nil {
		return ClientAdmission{}, err
	}
	issuerID := registration.UserSessionIssuerID.UUID
	q := usersessionsrepo.New(tx)
	issuer, err := q.GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: issuerID, ProjectID: project.ID, OrganizationID: principal.OrganizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ClientAdmission{}, ErrRegistrationInvalid
	}
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("load platform mcp client admission issuer: %w", err)
	}
	urls, err := s.customClientURLs(ctx, q, project.ID, principal.OrganizationID, issuerID)
	if err != nil {
		return ClientAdmission{}, err
	}
	attached, err := registrationIssuerAttached(ctx, platformrepo.New(tx).GetPlatformMCPServerIssuerAttachment, registration, issuerID, project.ID)
	if err != nil {
		return ClientAdmission{}, err
	}
	// The redirect policy is reported only while the MCP still signs in
	// through this issuer, so a replaced attachment never shows the former
	// issuer's hosts as this MCP's.
	result := clientAdmission(issuer, urls, includeRedirectInventory && attached)
	if !includeRedirectInventory {
		return result, nil
	}
	if !attached {
		if hosts != nil {
			return ClientAdmission{}, ErrClientAdmissionSharedIssuer
		}
		return result, nil
	}
	dedicated, err := dedicatedRedirectHostIssuer(ctx, q, issuer, registration, principal.OrganizationID, project.ID)
	if err != nil {
		return ClientAdmission{}, err
	}
	if dedicated {
		clients, err := s.registeredRedirectClients(ctx, tx, issuer.ID, principal.OrganizationID, project.ID, false)
		if errors.Is(err, ErrClientAdmissionInventoryTooLarge) && hosts == nil {
			// The settings stay readable; only the review needs the inventory.
			result.RegisteredRedirectClientsOmitted = redirectInventoryOmittedTooLarge
			return result, nil
		}
		if errors.Is(err, ErrClientAdmissionSharedIssuer) && hosts == nil {
			// A plain read still reports the settings, without an inventory
			// that would miss registrations sign-in serves.
			return result, nil
		}
		if err != nil {
			return ClientAdmission{}, err
		}
		result.RegisteredRedirectClients = &clients
		if hosts != nil {
			preview, err := previewRedirectHosts(issuer, registration.ID, hosts, clients)
			if err != nil {
				return ClientAdmission{}, err
			}
			result.RedirectHostPreview = &preview
		}
	} else if hosts != nil {
		return ClientAdmission{}, ErrClientAdmissionSharedIssuer
	}
	return result, nil
}

// Set writes a confirmed admission change. The caller is responsible for having
// obtained explicit user confirmation: this changes which MCP clients may
// authorize against the registered server, and either mode set to disabled
// also withdraws that mechanism from the issuer's RFC 8414 metadata.
func (s *ClientAdmissionService) Set(ctx context.Context, principal Principal, project ResolvedProject, registrationID uuid.UUID, change ClientAdmissionChange, includeRedirectPolicy bool) (ClientAdmission, error) {
	if !s.valid() || principal.OrganizationID == "" || principal.UserID == "" || project.ID == uuid.Nil || registrationID == uuid.Nil {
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

	registration, err := s.admissionRegistration(ctx, tx, principal, project, registrationID)
	if err != nil {
		return ClientAdmission{}, err
	}
	issuerID := registration.UserSessionIssuerID.UUID
	q := usersessionsrepo.New(tx)
	// Hold the MCP's attachment through commit, taken before the issuer lock
	// as a management update of the server does, so the issuer written and
	// reported is still the one this MCP signs in through when it commits.
	attached, err := registrationIssuerAttached(ctx, func(ctx context.Context, arg platformrepo.GetPlatformMCPServerIssuerAttachmentParams) (uuid.NullUUID, error) {
		return platformrepo.New(tx).LockPlatformMCPServerIssuerAttachment(ctx, platformrepo.LockPlatformMCPServerIssuerAttachmentParams(arg))
	}, registration, issuerID, project.ID)
	if err != nil {
		return ClientAdmission{}, err
	}
	if hosts != nil && !attached {
		return ClientAdmission{}, ErrClientAdmissionStaleReview
	}
	// Take the lifecycle locks in advisory-then-row order. This serializes with
	// EMA preparation and owner binding; the admission mode does not affect
	// identity-chaining bindings, so changing it is not guarded.
	if err := lifecycle.LockUserIssuer(ctx, tx, principal.OrganizationID, project.ID, issuerID); err != nil {
		return ClientAdmission{}, fmt.Errorf("lock platform mcp client admission issuer: %w", err)
	}
	existing, err := q.GetProjectUserSessionIssuerByID(ctx, usersessionsrepo.GetProjectUserSessionIssuerByIDParams{ID: issuerID, ProjectID: project.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ClientAdmission{}, ErrRegistrationInvalid
	}
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("load platform mcp client admission issuer: %w", err)
	}
	if hosts != nil {
		// The issuer row lock also conflicts with foreign-key checks on new
		// attachments. Read live attachments after taking the lock; registration
		// ownership alone does not establish that this setting only affects one MCP.
		dedicated, err := dedicatedRedirectHostIssuer(ctx, q, existing, registration, principal.OrganizationID, project.ID)
		if err != nil {
			return ClientAdmission{}, err
		}
		if !dedicated {
			return ClientAdmission{}, ErrClientAdmissionSharedIssuer
		}
		// Lock the listed clients so their callbacks match the token checked
		// below until this policy commits.
		clients, err := s.registeredRedirectClients(ctx, tx, issuerID, principal.OrganizationID, project.ID, true)
		if err != nil {
			return ClientAdmission{}, err
		}
		token, err := redirectHostReviewTokenFor(existing, registration.ID, hosts, clients)
		if err != nil {
			return ClientAdmission{}, err
		}
		if change.RedirectHostReviewToken != token {
			return ClientAdmission{}, ErrClientAdmissionStaleReview
		}
	}
	updated, err := q.UpdateUserSessionIssuer(ctx, usersessionsrepo.UpdateUserSessionIssuerParams{
		// Omitted fields keep their stored values: only the settings the
		// change sets are written here.
		Slug:                                   pgtype.Text{String: "", Valid: false},
		AuthnChallengeMode:                     pgtype.Text{String: "", Valid: false},
		SessionDuration:                        pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: false},
		SessionInactivityTimeoutSeconds:        pgtype.Int4{Int32: 0, Valid: false},
		ClientIDMetadataAdmissionMode:          conv.ToPGTextEmpty(change.Mode),
		DynamicClientRegistrationAdmissionMode: conv.ToPGTextEmpty(change.DynamicClientRegistrationMode),
		AllowedRedirectHosts:                   hosts,
		ID:                                     issuerID,
		ProjectID:                              project.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ClientAdmission{}, ErrRegistrationInvalid
	}
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("update platform mcp client admission: %w", err)
	}
	if err := s.audit.LogUserSessionIssuerUpdate(ctx, tx, audit.LogUserSessionIssuerUpdateEvent{
		OrganizationID:                  principal.OrganizationID,
		ProjectID:                       project.ID,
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
	urls, err := s.customClientURLs(ctx, q, project.ID, principal.OrganizationID, issuerID)
	if err != nil {
		return ClientAdmission{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ClientAdmission{}, fmt.Errorf("commit platform mcp client admission update: %w", err)
	}
	// Like a read, report the policy only while the MCP signs in through
	// this issuer; the attachment lock held that true through commit.
	return clientAdmission(updated, urls, attached && (includeRedirectPolicy || hosts != nil)), nil
}

// admissionRegistration resolves a complete registration the
// caller may act on. An incomplete registration has no issuer to configure yet.
func (s *ClientAdmissionService) admissionRegistration(ctx context.Context, db platformrepo.DBTX, principal Principal, project ResolvedProject, registrationID uuid.UUID) (platformrepo.PlatformMcpCatalogRegistration, error) {
	registration, err := lifecycleRegistration(ctx, platformrepo.New(db), principal, project.ID, registrationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return platformrepo.PlatformMcpCatalogRegistration{}, ErrRegistrationInvalid
	}
	if err != nil {
		return platformrepo.PlatformMcpCatalogRegistration{}, fmt.Errorf("load platform mcp client admission registration: %w", err)
	}
	// Ownership matters here as it does for metadata updates: an issuer this
	// registration did not create may serve other MCPs, and an admission mode is
	// a property of the issuer, not of one server attached to it.
	if registration.Status != registrationStatusRegistered || !registrationComponentsComplete(registration) || !registration.UserSessionIssuerOwned {
		return platformrepo.PlatformMcpCatalogRegistration{}, ErrRegistrationInvalid
	}
	return registration, nil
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
	}
}

type issuerAttachmentQuery func(context.Context, platformrepo.GetPlatformMCPServerIssuerAttachmentParams) (uuid.NullUUID, error)

// registrationIssuerAttached reports whether the registration's MCP server
// is still attached to the issuer the registration recorded.
func registrationIssuerAttached(ctx context.Context, query issuerAttachmentQuery, registration platformrepo.PlatformMcpCatalogRegistration, issuerID, projectID uuid.UUID) (bool, error) {
	if !registration.McpServerID.Valid {
		return false, nil
	}
	attached, err := query(ctx, platformrepo.GetPlatformMCPServerIssuerAttachmentParams{ID: registration.McpServerID.UUID, ProjectID: projectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load platform mcp server issuer attachment: %w", err)
	}
	return attached.Valid && attached.UUID == issuerID, nil
}
