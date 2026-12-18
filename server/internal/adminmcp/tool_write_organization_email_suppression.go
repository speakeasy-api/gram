//nolint:exhaustruct_v5 // MCP SDK manifests intentionally use documented optional defaults.
package adminmcp

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/speakeasy-api/gram/server/internal/admin"
)

type OrganizationEmailSuppressionInput struct {
	OrganizationID string `json:"organization_id" jsonschema:"Exact canonical organization ID from find_organizations, not a slug"`
	Suppressed     bool   `json:"suppressed" jsonschema:"Desired manual suppression of routine nonmarketing email; clearing never clears automatic trial suppression"`
}

type organizationEmailSuppressionReceipt struct {
	Before admin.OrganizationEmailSuppressionState `json:"before"`
	After  admin.OrganizationEmailSuppressionState `json:"after"`
}

type organizationEmailSuppressionWriter struct {
	runner         *writeRunner
	writes         WriteConfig
	requireEnabled func() error
}

func (w *organizationEmailSuppressionWriter) apply(ctx context.Context, input OrganizationEmailSuppressionInput) (organizationEmailSuppressionReceipt, error) {
	authority, err := requireWriteAuthority(ctx, w.writes, OperationSetOrganizationEmailSuppression)
	if err != nil {
		return organizationEmailSuppressionReceipt{}, err
	}
	if w.requireEnabled == nil {
		return organizationEmailSuppressionReceipt{}, ErrWriteDisabled
	}
	if err := w.requireEnabled(); err != nil {
		return organizationEmailSuppressionReceipt{}, err
	}
	if err := checkWriteTarget(input.OrganizationID); err != nil {
		return organizationEmailSuppressionReceipt{}, err
	}
	return runWrite(ctx, w.runner, authority, writeTarget{OrganizationID: input.OrganizationID}, func(ctx context.Context, tx pgx.Tx) (organizationEmailSuppressionReceipt, error) {
		before, err := admin.ReadOrganizationEmailSuppression(ctx, tx, input.OrganizationID, true)
		if err != nil {
			return organizationEmailSuppressionReceipt{}, fmt.Errorf("read organization email suppression: %w", err)
		}
		ctx, actor, displayName := staffMutation(ctx, authority)
		after, err := admin.SetOrganizationEmailSuppressionTx(ctx, tx, input.OrganizationID, input.Suppressed, actor, displayName)
		if err != nil {
			return organizationEmailSuppressionReceipt{}, fmt.Errorf("set organization email suppression: %w", err)
		}
		return organizationEmailSuppressionReceipt{Before: before, After: after}, nil
	})
}

func (w *organizationEmailSuppressionWriter) register(server *mcp.Server) {
	addWriteTool(server, &mcp.Tool{Name: string(OperationSetOrganizationEmailSuppression), Title: "Set Organization Email Suppression", Description: "Set or clear manual routine nonmarketing email suppression for one exact organization. Read get_organization_summary first: manual and automatic trial suppression are independent. Clearing manual suppression never clears demotion. Does not change marketing consent or send email."}, w.apply)
}
