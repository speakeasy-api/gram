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
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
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
)

// ClientAdmission is the CIMD admission state of one registered MCP's session
// issuer. Mode is always the EFFECTIVE mode: an issuer that never had one set
// reports the resolved default, matching what the dashboard shows.
type ClientAdmission struct {
	Mode                      string
	AllowedModes              []string
	CustomClientURLs          []string
	AllowedRedirectHosts      []string
	RegisteredRedirectClients *[]RegisteredRedirectClient
	RedirectHostPreview       *RedirectHostPreview
}

// ClientAdmissionService reads and writes the CIMD admission policy of the
// session issuer a Platform MCP registration owns. It is the tool-surface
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
	result := clientAdmission(issuer, urls)
	if !includeRedirectInventory {
		return result, nil
	}
	dedicated, err := dedicatedRedirectHostIssuer(ctx, q, issuer, registration, principal.OrganizationID, project.ID)
	if err != nil {
		return ClientAdmission{}, err
	}
	if dedicated {
		clients, err := registeredRedirectClients(ctx, q, issuer.ID, principal.OrganizationID, project.ID)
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

// Set patches the admission mode and/or redirect hosts. The caller is
// responsible for having obtained explicit user confirmation of the changes.
func (s *ClientAdmissionService) Set(ctx context.Context, principal Principal, project ResolvedProject, registrationID uuid.UUID, mode string, allowedRedirectHosts []string, redirectHostReviewToken string) (ClientAdmission, error) {
	if !s.valid() || principal.OrganizationID == "" || principal.UserID == "" || project.ID == uuid.Nil || registrationID == uuid.Nil {
		return ClientAdmission{}, ErrClientAdmissionUnavailable
	}
	// Validated here as well as at the tool boundary: the enum documented on
	// the tool schema only guards a well-behaved client.
	if (mode == "" && allowedRedirectHosts == nil) || (mode != "" && !admission.IsValidMode(mode)) {
		return ClientAdmission{}, ErrClientAdmissionInvalid
	}

	hosts, err := oauthwire.NormalizeRedirectHosts(allowedRedirectHosts)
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
		clients, err := registeredRedirectClients(ctx, q, issuerID, principal.OrganizationID, project.ID)
		if err != nil {
			return ClientAdmission{}, err
		}
		token, err := redirectHostReviewTokenFor(existing, registration.ID, hosts, clients)
		if err != nil {
			return ClientAdmission{}, err
		}
		if redirectHostReviewToken != token {
			return ClientAdmission{}, ErrClientAdmissionStaleReview
		}
	}
	updated, err := q.UpdateUserSessionIssuer(ctx, usersessionsrepo.UpdateUserSessionIssuerParams{
		// Omitted fields keep their stored values.
		Slug:                          pgtype.Text{String: "", Valid: false},
		AuthnChallengeMode:            pgtype.Text{String: "", Valid: false},
		SessionDuration:               pgtype.Interval{Microseconds: 0, Days: 0, Months: 0, Valid: false},
		ClientIDMetadataAdmissionMode: pgtype.Text{String: mode, Valid: mode != ""},
		AllowedRedirectHosts:          hosts,
		ID:                            issuerID,
		ProjectID:                     project.ID,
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
	return clientAdmission(updated, urls), nil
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

func clientAdmission(issuer usersessionsrepo.UserSessionIssuer, urls []string) ClientAdmission {
	mode, _ := admission.ResolveMode(issuer.ClientIDMetadataAdmissionMode.String, issuer.ClientIDMetadataAdmissionMode.Valid)
	allowed := make([]string, 0, len(admission.Modes()))
	for _, value := range admission.Modes() {
		allowed = append(allowed, string(value))
	}
	return ClientAdmission{
		Mode: string(mode), AllowedModes: allowed, CustomClientURLs: urls,
		AllowedRedirectHosts:      append([]string{}, issuer.AllowedRedirectHosts...),
		RegisteredRedirectClients: nil, RedirectHostPreview: nil,
	}
}
