package platformmcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/conv"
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
}

// LocksOutNewClients reports that the issuer accepts neither client ID
// metadata documents nor dynamic registration, so no new client can onboard
// without an operator registering it.
func (a ClientAdmission) LocksOutNewClients() bool {
	return admission.Mode(a.Mode) == admission.ModeDisabled && dcr.Mode(a.DynamicClientRegistrationMode) == dcr.ModeDisabled
}

// ClientAdmissionChange is one confirmed change to a registered MCP's client
// admission. An empty field leaves that setting as it is; at least one is set.
type ClientAdmissionChange struct {
	// Mode is the CIMD admission mode to write.
	Mode string

	// DynamicClientRegistrationMode is the DCR admission mode to write.
	DynamicClientRegistrationMode string
}

// valid reports whether the change sets at least one mode and every mode it
// sets is writable.
func (c ClientAdmissionChange) valid() bool {
	if c.Mode == "" && c.DynamicClientRegistrationMode == "" {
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
}

func NewClientAdmissionService(db *pgxpool.Pool, auditLogger *audit.Logger) *ClientAdmissionService {
	return &ClientAdmissionService{db: db, audit: auditLogger}
}

func (s *ClientAdmissionService) valid() bool {
	return s != nil && s.db != nil && s.audit != nil
}

func (s *ClientAdmissionService) Get(ctx context.Context, principal Principal, project ResolvedProject, registrationID uuid.UUID) (ClientAdmission, error) {
	if !s.valid() || principal.OrganizationID == "" || principal.UserID == "" || project.ID == uuid.Nil || registrationID == uuid.Nil {
		return ClientAdmission{}, ErrClientAdmissionUnavailable
	}
	issuerID, err := s.registrationIssuer(ctx, s.db, principal, project, registrationID)
	if err != nil {
		return ClientAdmission{}, err
	}
	q := usersessionsrepo.New(s.db)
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
	return clientAdmission(issuer, urls), nil
}

// Set writes a confirmed admission change. The caller is responsible for having
// obtained explicit user confirmation: this changes which MCP clients may
// authorize against the registered server, and either mode set to disabled
// also withdraws that mechanism from the issuer's RFC 8414 metadata.
func (s *ClientAdmissionService) Set(ctx context.Context, principal Principal, project ResolvedProject, registrationID uuid.UUID, change ClientAdmissionChange) (ClientAdmission, error) {
	if !s.valid() || principal.OrganizationID == "" || principal.UserID == "" || project.ID == uuid.Nil || registrationID == uuid.Nil {
		return ClientAdmission{}, ErrClientAdmissionUnavailable
	}
	// Validated here as well as at the tool boundary: the enum documented on
	// the tool schema only guards a well-behaved client.
	if !change.valid() {
		return ClientAdmission{}, ErrClientAdmissionInvalid
	}

	tx, err := s.db.Begin(ctx)
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("begin platform mcp client admission update: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	issuerID, err := s.registrationIssuer(ctx, tx, principal, project, registrationID)
	if err != nil {
		return ClientAdmission{}, err
	}
	q := usersessionsrepo.New(tx)
	// Take the lifecycle locks in advisory-then-row order. This serializes with
	// EMA preparation and owner binding; the admission mode does not affect
	// identity-chaining bindings, so changing it is not guarded.
	if err := lifecycle.LockUserIssuer(ctx, tx, principal.OrganizationID, project.ID, issuerID); err != nil {
		return ClientAdmission{}, fmt.Errorf("lock platform mcp client admission issuer: %w", err)
	}
	existing, err := q.GetUserSessionIssuerByID(ctx, usersessionsrepo.GetUserSessionIssuerByIDParams{ID: issuerID, ProjectID: project.ID, OrganizationID: principal.OrganizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ClientAdmission{}, ErrRegistrationInvalid
	}
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("load platform mcp client admission issuer: %w", err)
	}
	updated, err := q.UpdateUserSessionIssuer(ctx, usersessionsrepo.UpdateUserSessionIssuerParams{
		// Omitted fields keep their stored values: only the admission modes
		// the change sets are written here.
		Slug:                                   pgtype.Text{String: "", Valid: false},
		AuthnChallengeMode:                     pgtype.Text{String: "", Valid: false},
		SessionDuration:                        pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: false},
		ClientIDMetadataAdmissionMode:          conv.ToPGTextEmpty(change.Mode),
		DynamicClientRegistrationAdmissionMode: conv.ToPGTextEmpty(change.DynamicClientRegistrationMode),
		ID:                                     issuerID,
		ProjectID:                              project.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ClientAdmission{}, ErrRegistrationInvalid
	}
	if err != nil {
		return ClientAdmission{}, fmt.Errorf("update platform mcp client admission mode: %w", err)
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
		return ClientAdmission{}, fmt.Errorf("audit platform mcp client admission mode: %w", err)
	}
	urls, err := s.customClientURLs(ctx, q, project.ID, principal.OrganizationID, issuerID)
	if err != nil {
		return ClientAdmission{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return ClientAdmission{}, fmt.Errorf("commit platform mcp client admission update: %w", err)
	}
	return clientAdmission(updated, urls), nil
}

// registrationIssuer resolves the session issuer of a complete registration the
// caller may act on. An incomplete registration has no issuer to configure yet.
func (s *ClientAdmissionService) registrationIssuer(ctx context.Context, db platformrepo.DBTX, principal Principal, project ResolvedProject, registrationID uuid.UUID) (uuid.UUID, error) {
	registration, err := lifecycleRegistration(ctx, platformrepo.New(db), principal, project.ID, registrationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, ErrRegistrationInvalid
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("load platform mcp client admission registration: %w", err)
	}
	// Ownership matters here as it does for metadata updates: an issuer this
	// registration did not create may serve other MCPs, and an admission mode is
	// a property of the issuer, not of one server attached to it.
	if registration.Status != registrationStatusRegistered || !registrationComponentsComplete(registration) || !registration.UserSessionIssuerOwned {
		return uuid.Nil, ErrRegistrationInvalid
	}
	return registration.UserSessionIssuerID.UUID, nil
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
func clientAdmission(issuer usersessionsrepo.UserSessionIssuer, urls []string) ClientAdmission {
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
	return ClientAdmission{
		Mode:                                  string(mode),
		AllowedModes:                          allowed,
		CustomClientURLs:                      urls,
		DynamicClientRegistrationMode:         string(dcrMode),
		DynamicClientRegistrationAllowedModes: dcrAllowed,
	}
}
