package admin

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/orgexecution"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// SuspendOrganizationExecutionTx atomically retires outstanding execution and
// audits each changed trigger. The caller must hold the canonical organization
// metadata UPDATE lock and commit this transaction together with the access change.
func SuspendOrganizationExecutionTx(ctx context.Context, tx pgx.Tx, auditLogger *audit.Logger, organizationID string, actor urn.Principal, actorDisplayName *string) error {
	if err := orgexecution.SuspendTx(ctx, tx, auditLogger, organizationID, actor, actorDisplayName); err != nil {
		return fmt.Errorf("suspend organization execution: %w", err)
	}
	return nil
}
