//nolint:exhaustruct_v5 // MCP SDK manifests and failure results use documented zero values.
package adminmcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/plugins"
)

const customDomainDeleteSideEffects = "Soft-deletes the custom domain and any attached MCP endpoints, records tenant audit events with admin_mcp acting surface, terminates any running verification workflow, and dispatches Kubernetes cleanup reconciliation. A verified or provisioned domain requires that cleanup; for any other domain it is dispatched when available. Cleanup removes ingresses annotated with this domain's ID, and bindings that other deleted domains on the same hostname still hold, each under its own domain ID. Retrying a deleted domain redispatches its cleanup."

// DeleteCustomDomainInput identifies one exact custom domain row owned by an
// organization.
type DeleteCustomDomainInput struct {
	// OrganizationID selects an exact canonical organization, never a slug.
	OrganizationID string `json:"organization_id" jsonschema:"Exact canonical organization ID from find_organizations or list_custom_domains, not a slug"`

	// CustomDomainID selects the exact custom domain row to delete.
	CustomDomainID string `json:"custom_domain_id" jsonschema:"Exact custom domain UUID from list_custom_domains"`
}

type deleteCustomDomainReceipt struct {
	OrganizationID       string `json:"organization_id"`
	CustomDomainID       string `json:"custom_domain_id"`
	Domain               string `json:"domain"`
	VerifiedBefore       bool   `json:"verified_before"`
	ActivatedBefore      bool   `json:"activated_before"`
	DeletedEndpointCount int    `json:"deleted_endpoint_count"`
	ReconcileDispatched  bool   `json:"reconcile_dispatched"`
	SideEffects          string `json:"side_effects"`
}

type customDomainDeleteWriter struct {
	runner              *writeRunner
	audit               *audit.Logger
	lifecycle           admin.CustomDomainLifecycle
	publicationRequests plugins.PublicationRequests
	writes              WriteConfig
}

func (w *customDomainDeleteWriter) apply(ctx context.Context, input DeleteCustomDomainInput) (deleteCustomDomainReceipt, error) {
	authority, err := requireWriteAuthority(ctx, w.writes, OperationDeleteCustomDomain)
	if err != nil {
		return deleteCustomDomainReceipt{}, err
	}
	if err := checkWriteTarget(input.OrganizationID); err != nil {
		return deleteCustomDomainReceipt{}, err
	}
	customDomainID, err := uuid.Parse(input.CustomDomainID)
	if err != nil {
		return deleteCustomDomainReceipt{}, errors.New("provide an exact custom domain UUID from list_custom_domains")
	}

	target := writeTarget{
		OrganizationID: input.OrganizationID,
		ResourceKind:   "custom_domain",
		ResourceID:     customDomainID.String(),
	}
	deleted, err := runWrite(ctx, w.runner, authority, target, func(ctx context.Context, tx pgx.Tx) (admin.DeletedCustomDomain, error) {
		ctx, actor, displayName := staffMutation(ctx, authority)
		res, err := admin.DeleteCustomDomainTx(ctx, tx, w.audit, input.OrganizationID, customDomainID, actor, displayName, w.lifecycle != nil, w.publicationRequests)
		switch {
		case errors.Is(err, admin.ErrCustomDomainNotFound):
			return admin.DeletedCustomDomain{}, ErrStaleState
		case errors.Is(err, admin.ErrCustomDomainPinned):
			return admin.DeletedCustomDomain{}, errors.New("custom domain is pinned by an active network ingress; detach the ingress first")
		case errors.Is(err, admin.ErrCustomDomainReconcileUnavailable):
			return admin.DeletedCustomDomain{}, errors.New("custom domain cleanup reconciliation is unavailable; verified or provisioned domains require Temporal")
		case err != nil:
			return admin.DeletedCustomDomain{}, fmt.Errorf("delete custom domain: %w", err)
		}
		return res, nil
	})
	if err != nil {
		return deleteCustomDomainReceipt{}, err
	}

	receipt := deleteCustomDomainReceipt{
		OrganizationID:       deleted.OrganizationID,
		CustomDomainID:       deleted.ID.String(),
		Domain:               deleted.Domain,
		VerifiedBefore:       deleted.Verified,
		ActivatedBefore:      deleted.Activated,
		DeletedEndpointCount: deleted.DeletedEndpointCount,
		ReconcileDispatched:  false,
		SideEffects:          customDomainDeleteSideEffects,
	}
	if w.lifecycle != nil {
		if err := w.lifecycle.TerminateCustomDomainRegistration(ctx, deleted.OrganizationID, deleted.Domain, deleted.ID, "custom domain deleted by staff"); err != nil {
			w.runner.logger.WarnContext(ctx, "terminate custom domain registration workflow", attr.SlogError(err), attr.SlogURLDomain(deleted.Domain))
		}
		if deleted.NeedsReconcile {
			if _, err := w.lifecycle.ExecuteCustomDomainReconcile(ctx, deleted.ID); err != nil {
				return deleteCustomDomainReceipt{}, fmt.Errorf("custom domain %s was deleted in Postgres but cleanup reconciliation did not start: %w", deleted.ID, err)
			}
			receipt.ReconcileDispatched = true
		}
	}
	return receipt, nil
}

func (w *customDomainDeleteWriter) register(server *mcp.Server) {
	addWriteTool(server, &mcp.Tool{
		Name:        string(OperationDeleteCustomDomain),
		Title:       "Delete Custom Domain",
		Description: "Delete one exact custom domain owned by an organization using its exact organization_id and custom_domain_id from list_custom_domains. " + customDomainDeleteSideEffects + " Refused when the domain is pinned by an active network ingress or when cleanup reconciliation is unavailable for a verified or provisioned domain.",
	}, w.apply)
}
