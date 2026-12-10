package usersessions

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// OrganizationIssuerCaller names the organization an organization MCP sign-in
// operation acts in and the person its audit entries record. A customer's
// caller comes from their session; staff name the organization explicitly.
type OrganizationIssuerCaller struct {
	// OrganizationID is the organization the operation reads and writes.
	OrganizationID string

	// UserID is the acting person's principal id: a Speakeasy user id, or a
	// staff member's admin sign-in subject.
	UserID string

	// DisplayName names the actor in audit entries.
	DisplayName *string
}

func (c OrganizationIssuerCaller) actor() urn.Principal {
	return urn.NewPrincipal(urn.PrincipalTypeUser, c.UserID)
}

func callerFromAuthContext(authCtx *contextvalues.AuthContext) OrganizationIssuerCaller {
	return OrganizationIssuerCaller{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         authCtx.UserID,
		DisplayName:    authCtx.Email,
	}
}

// NewOrganizationIssuerService builds a Service for the admin server, which
// consolidates organization MCP sign-ins for staff. It holds only what the
// explicit-caller operations need: CreateOrganizationIssuer,
// ListOrganizationIssuers, IssuerConsolidationSummaries,
// RenameOrganizationIssuer, PreviewOrganizationIssuerMigration, and
// MigrateOrganizationIssuer. Nothing else may be called on it, and it is never
// attached to a mux.
func NewOrganizationIssuerService(logger *slog.Logger, tracerProvider trace.TracerProvider, db *pgxpool.Pool, auditLogger *audit.Logger, sharedHosts authserver.Hosts) *Service {
	logger = logger.With(attr.SlogComponent("usersessions"))

	return &Service{
		aiCatalog:                    nil,
		codeModeSelection:            nil,
		tracer:                       tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/usersessions"),
		logger:                       logger,
		db:                           db,
		auth:                         nil,
		sessions:                     nil,
		authz:                        nil,
		chatSessions:                 nil,
		audit:                        auditLogger,
		signer:                       nil,
		serverURL:                    "",
		sharedHosts:                  sharedHosts,
		dashboardInspectClientID:     "",
		dashboardInspectRedirectURIs: nil,
		cimdResolver:                 nil,
		revoker:                      nil,
		verifyLimiter:                nil,
	}
}

// IssuerConsolidationSummary is what staff weigh before consolidating an
// issuer.
type IssuerConsolidationSummary struct {
	// MCPServerCount counts the live MCP servers and meta MCP servers attached
	// to the issuer, as ListMcpServers lists them.
	MCPServerCount int

	// HostedMCPServerCount counts the attached MCP servers that are hosted.
	HostedMCPServerCount int

	// CreatedByPlatformMCPSetup reports whether Platform MCP setup created the
	// issuer.
	CreatedByPlatformMCPSetup bool
}

// IssuerConsolidationSummaries summarizes each of the organization's issuers
// in issuerIDs. An id outside the organization is left out.
func (s *Service) IssuerConsolidationSummaries(ctx context.Context, organizationID string, issuerIDs []uuid.UUID) (map[uuid.UUID]IssuerConsolidationSummary, error) {
	rows, err := repo.New(s.db).ListUserSessionIssuerConsolidationSummaries(ctx, repo.ListUserSessionIssuerConsolidationSummariesParams{
		OrganizationID: organizationID,
		IssuerIds:      issuerIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("list MCP sign-in consolidation summaries: %w", err)
	}

	summaries := make(map[uuid.UUID]IssuerConsolidationSummary, len(rows))
	for _, row := range rows {
		summaries[row.ID] = IssuerConsolidationSummary{
			MCPServerCount:            int(row.McpServerCount),
			HostedMCPServerCount:      int(row.HostedMcpServerCount),
			CreatedByPlatformMCPSetup: row.CreatedByPlatformMcpSetup,
		}
	}
	return summaries, nil
}
