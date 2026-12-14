package mcpendpoints

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins/configwrite"
	pluginsrepo "github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

// requireEndpointPackageWrite checks both backends of a rebind before mutation.
func requireEndpointPackageWrite(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext, serverIDs []uuid.NullUUID, gatewayIDs ...uuid.NullUUID) error {
	if configwrite.Refusal(ctx) == nil {
		return nil
	}
	attached, err := hasPluginMembershipForEndpoint(ctx, pluginsrepo.New(tx), *authCtx.ProjectID, serverIDs, gatewayIDs)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "check endpoint plugin membership")
	}
	if !attached {
		return nil
	}
	if err := configwrite.Require(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID); err != nil {
		return fmt.Errorf("authorize marketplace package change: %w", err)
	}
	return nil
}

// requestPublicationForMCPMembership only enqueues when an affected backend is
// distributed by a plugin. The probes share the endpoint mutation transaction.
func (s *Service) requestPublicationForMCPMembership(ctx context.Context, tx pgx.Tx, authCtx *contextvalues.AuthContext, serverIDs []uuid.NullUUID, gatewayIDs ...uuid.NullUUID) error {
	// Without outbox emission there is no need to probe membership, but
	// the package-content lock must still serialize this mutation with a pause.
	if !s.publicationRequests.Enabled {
		if err := s.publicationRequests.Project(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID); err != nil {
			return fmt.Errorf("lock plugin package content: %w", err)
		}
		return nil
	}
	attached, err := hasPluginMembershipForEndpoint(ctx, pluginsrepo.New(tx), *authCtx.ProjectID, serverIDs, gatewayIDs)
	if err != nil {
		return err
	}
	if !attached {
		return nil
	}
	if err := s.publicationRequests.Project(ctx, tx, authCtx.ActiveOrganizationID, *authCtx.ProjectID, authCtx.UserID); err != nil {
		return fmt.Errorf("request plugin publication: %w", err)
	}
	return nil
}
