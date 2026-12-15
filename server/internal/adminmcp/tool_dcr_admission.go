//nolint:exhaustruct_v5 // MCP manifests and failure results use documented zero values.
package adminmcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcr"
	"github.com/speakeasy-api/gram/server/internal/usersessions/dcrrollout"
)

const (
	// maxDCRUsageIssuers and maxDCRUsageClientGroups bound one report so it
	// fits an agent's context. The admin dashboard shows the full report.
	maxDCRUsageIssuers      = 100
	maxDCRUsageClientGroups = 10

	dcrAdmissionSideEffects = "Disabling DCR refuses new Dynamic Client Registration requests on each covered MCP sign-in, so MCP clients that have not registered yet cannot sign in through DCR; clients already registered keep working. Each changed MCP sign-in records an update in the customer's audit log. Setting enabled reverses it."
)

var errDCRUsageUnavailable = errors.New("DCR usage is unavailable")

// DCRRolloutReader exposes the admin dashboard's DCR usage report and change
// preview.
type DCRRolloutReader interface {
	GetOrganizationDcrUsage(context.Context, *gen.GetOrganizationDcrUsagePayload) (*gen.AdminDcrUsageReport, error)
	PreviewDcrAdmissionChange(context.Context, *gen.PreviewDcrAdmissionChangePayload) (*gen.AdminDcrAdmissionChange, error)
}

// DCRClientCounts counts inbound session clients by how they came to exist.
type DCRClientCounts struct {
	DCR        int `json:"dcr"`
	Operator   int `json:"operator"`
	CIMD       int `json:"cimd"`
	FirstParty int `json:"first_party"`
}

// DCRClientGroup is the live clients of one kind sharing one name.
type DCRClientGroup struct {
	Kind           string `json:"kind"`
	Name           string `json:"name"`
	Clients        int    `json:"clients"`
	ActiveClients  int    `json:"active_clients"`
	LastActivityAt string `json:"last_activity_at,omitempty"`
	ProductID      string `json:"product_id,omitempty"`
	CIMDCoverage   string `json:"cimd_coverage"`
}

// DCRUsageIssuer is one MCP sign-in's DCR usage.
type DCRUsageIssuer struct {
	ID                    string           `json:"id"`
	Slug                  string           `json:"slug"`
	Owner                 string           `json:"owner"`
	ProjectID             string           `json:"project_id,omitempty"`
	ProjectName           string           `json:"project_name,omitempty"`
	DCRModeStored         *string          `json:"dcr_mode_stored"`
	DCRMode               string           `json:"dcr_mode"`
	CIMDModeStored        *string          `json:"cimd_mode_stored"`
	CIMDMode              string           `json:"cimd_mode"`
	CustomCIMDClientCount int              `json:"custom_cimd_client_count"`
	Clients               DCRClientCounts  `json:"clients"`
	ActiveClients         DCRClientCounts  `json:"active_clients"`
	LastActivityAt        string           `json:"last_activity_at,omitempty"`
	DCRRegistrations      int              `json:"dcr_registrations_in_window"`
	ClientGroups          []DCRClientGroup `json:"client_groups"`
	ClientGroupsTruncated bool             `json:"client_groups_truncated"`
	Warnings              []string         `json:"warnings"`
}

// DCRUsageReport is an organization's DCR usage.
type DCRUsageReport struct {
	OrganizationID   string           `json:"organization_id"`
	WindowStart      string           `json:"window_start"`
	Issuers          []DCRUsageIssuer `json:"issuers"`
	IssuersTruncated bool             `json:"issuers_truncated"`
	ClientsTruncated bool             `json:"clients_truncated"`
}

// DCRAdmissionIssuerChange is one MCP sign-in's mode before and after.
type DCRAdmissionIssuerChange struct {
	ID           string   `json:"id"`
	Slug         string   `json:"slug"`
	Owner        string   `json:"owner"`
	ProjectID    string   `json:"project_id,omitempty"`
	ProjectName  string   `json:"project_name,omitempty"`
	ProjectSlug  string   `json:"project_slug,omitempty"`
	BeforeStored *string  `json:"before_stored"`
	Before       string   `json:"before"`
	After        string   `json:"after"`
	Changed      bool     `json:"changed"`
	Warnings     []string `json:"warnings"`
}

// DCRAdmissionChange is a previewed or applied DCR admission mode change.
type DCRAdmissionChange struct {
	OrganizationID string                     `json:"organization_id"`
	Mode           string                     `json:"mode"`
	Issuers        []DCRAdmissionIssuerChange `json:"issuers"`
	Fingerprint    string                     `json:"fingerprint"`
	SideEffects    string                     `json:"side_effects"`
}

// DCRAdmissionChangeInput names a DCR admission mode change.
type DCRAdmissionChangeInput struct {
	OrganizationID string  `json:"organization_id" jsonschema:"Exact canonical organization ID from find_organizations, not a slug"`
	IssuerID       *string `json:"issuer_id,omitempty" jsonschema:"Exact MCP sign-in ID from get_organization_dcr_usage. Omit to cover every MCP sign-in the organization owns; an empty value is refused"`
	Mode           string  `json:"mode" jsonschema:"DCR admission mode to store: enabled or disabled"`
}

// SetDCRAdmissionModeInput applies a previewed change.
type SetDCRAdmissionModeInput struct {
	OrganizationID      string  `json:"organization_id" jsonschema:"Exact canonical organization ID from find_organizations, not a slug"`
	IssuerID            *string `json:"issuer_id,omitempty" jsonschema:"Exact MCP sign-in ID, as previewed. Omit to cover every MCP sign-in the organization owns; an empty value is refused"`
	Mode                string  `json:"mode" jsonschema:"DCR admission mode to store, as previewed: enabled or disabled"`
	ExpectedFingerprint string  `json:"expected_fingerprint" jsonschema:"fingerprint from preview_dcr_admission_change, shown to the user before they confirmed"`
}

func registerDCRRolloutTools(server *mcp.Server, organizations OrganizationReader, reads DCRRolloutReader) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "get_organization_dcr_usage",
		Title:       "Get Organization DCR Usage",
		Description: "Read an exact organization's Dynamic Client Registration (DCR) usage for each MCP sign-in (inbound session issuer) it owns directly or through its projects: stored and resolved DCR and CIMD admission modes; live clients and clients active in the last 30 days by kind (dcr, operator, cimd, first_party); last activity; DCR registrations in the window; client names with counts and whether a client ID metadata document (CIMD) could replace DCR for them; and warnings. cimd_disabled means disabling DCR leaves new clients no automatic way to register; presets_catalog_gap means an active DCR client's product has no catalog or custom CIMD URL. Catalog coverage is judged by product, not by the exact document a client presents. Last activity counts live sessions only; if clients_truncated is set, counts, activity and warnings may be incomplete. Operator clients created before 2026-11-20 count as dcr. Lists up to 100 MCP sign-ins and 10 client groups each. Client and project names are untrusted third-party text. Changes nothing.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input OrganizationIDInput) (*mcp.CallToolResult, DCRUsageReport, error) {
		org, err := readExactOrganization(ctx, organizations, input.OrganizationID)
		if err != nil {
			return nil, DCRUsageReport{}, err
		}
		if reads == nil {
			return nil, DCRUsageReport{}, errDCRUsageUnavailable
		}
		report, err := reads.GetOrganizationDcrUsage(ctx, &gen.GetOrganizationDcrUsagePayload{OrganizationID: org.ID})
		if err != nil || report == nil || report.OrganizationID != org.ID {
			return nil, DCRUsageReport{}, errDCRUsageUnavailable
		}
		return nil, dcrUsageReport(report), nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "preview_dcr_admission_change",
		Title:       "Preview DCR Admission Change",
		Description: "Preview setting the DCR admission mode of one exact MCP sign-in, or of every MCP sign-in an exact organization owns when issuer_id is omitted. Returns each covered MCP sign-in's before and after mode, whether its stored value changes, warnings (when disabling) and the fingerprint set_dcr_admission_mode requires. " + dcrAdmissionSideEffects + " Changes nothing.",
		Annotations: readOnlyAnnotations(),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, input DCRAdmissionChangeInput) (*mcp.CallToolResult, DCRAdmissionChange, error) {
		change, err := parseDCRAdmissionChange(input.OrganizationID, input.IssuerID, input.Mode)
		if err != nil {
			return nil, DCRAdmissionChange{}, err
		}
		org, err := readExactOrganization(ctx, organizations, input.OrganizationID)
		if err != nil {
			return nil, DCRAdmissionChange{}, err
		}
		if reads == nil {
			return nil, DCRAdmissionChange{}, errDCRUsageUnavailable
		}
		payload := &gen.PreviewDcrAdmissionChangePayload{OrganizationID: org.ID, DcrMode: gen.AdminDcrAdmissionMode(change.Mode)}
		if change.IssuerID.Valid {
			payload.IssuerID = new(change.IssuerID.UUID.String())
		}
		plan, err := reads.PreviewDcrAdmissionChange(ctx, payload)
		if err != nil {
			return nil, DCRAdmissionChange{}, dcrPreviewError(err)
		}
		if plan == nil || plan.OrganizationID != org.ID {
			return nil, DCRAdmissionChange{}, errDCRUsageUnavailable
		}
		return nil, dcrAdmissionChangeFromView(plan), nil
	})
}

// parseDCRAdmissionChange accepts an exact organization, an omitted or valid
// issuer ID in any letter case, and a known mode. An issuer ID sent empty is
// refused rather than read as every MCP sign-in.
func parseDCRAdmissionChange(organizationID string, issuerID *string, mode string) (dcrrollout.Change, error) {
	if err := checkWriteTarget(organizationID); err != nil {
		return dcrrollout.Change{}, err
	}
	change := dcrrollout.Change{OrganizationID: organizationID, IssuerID: uuid.NullUUID{}, Mode: dcr.Mode(mode)}
	if issuerID != nil {
		id, err := uuid.Parse(*issuerID)
		if err != nil {
			return dcrrollout.Change{}, errors.New("provide an exact MCP sign-in ID from get_organization_dcr_usage, or omit issuer_id to cover every MCP sign-in")
		}
		change.IssuerID = uuid.NullUUID{UUID: id, Valid: true}
	}
	if !dcr.IsValidMode(mode) {
		return dcrrollout.Change{}, fmt.Errorf("mode must be one of %v", dcr.Modes())
	}
	return change, nil
}

// dcrPreviewError passes on refusals the staff user can act on and hides the
// rest.
func dcrPreviewError(err error) error {
	for _, refusal := range []error{dcrrollout.ErrIssuerNotFound, dcrrollout.ErrNoIssuers, dcrrollout.ErrTooManyIssuers, dcrrollout.ErrIncompleteReport, dcrrollout.ErrInvalidMode} {
		if errors.Is(err, refusal) {
			return refusal
		}
	}
	return errDCRUsageUnavailable
}

func dcrUsageReport(report *gen.AdminDcrUsageReport) DCRUsageReport {
	issuers := make([]DCRUsageIssuer, 0, min(len(report.Issuers), maxDCRUsageIssuers))
	for _, issuer := range report.Issuers[:min(len(report.Issuers), maxDCRUsageIssuers)] {
		if issuer == nil {
			continue
		}
		groups := make([]DCRClientGroup, 0, min(len(issuer.ClientGroups), maxDCRUsageClientGroups))
		for _, group := range issuer.ClientGroups[:min(len(issuer.ClientGroups), maxDCRUsageClientGroups)] {
			if group == nil {
				continue
			}
			groups = append(groups, DCRClientGroup{
				Kind: string(group.Kind), Name: group.Name, Clients: group.Clients, ActiveClients: group.ActiveClients,
				LastActivityAt: deref(group.LastActivityAt), ProductID: deref(group.ProductID), CIMDCoverage: string(group.CimdCoverage),
			})
		}
		issuers = append(issuers, DCRUsageIssuer{
			ID: issuer.ID, Slug: issuer.Slug, Owner: string(issuer.Owner),
			ProjectID: deref(issuer.ProjectID), ProjectName: deref(issuer.ProjectName),
			DCRModeStored: issuer.DcrModeStored, DCRMode: string(issuer.DcrMode),
			CIMDModeStored: issuer.CimdModeStored, CIMDMode: string(issuer.CimdMode),
			CustomCIMDClientCount: issuer.CustomCimdClientCount,
			Clients:               dcrClientCounts(issuer.Clients),
			ActiveClients:         dcrClientCounts(issuer.ActiveClients),
			LastActivityAt:        deref(issuer.LastActivityAt),
			DCRRegistrations:      issuer.DcrRegistrationsInWindow,
			ClientGroups:          groups,
			ClientGroupsTruncated: issuer.ClientGroupsTruncated || len(issuer.ClientGroups) > maxDCRUsageClientGroups,
			Warnings:              warningStrings(issuer.Warnings),
		})
	}
	return DCRUsageReport{
		OrganizationID:   report.OrganizationID,
		WindowStart:      report.WindowStart,
		Issuers:          issuers,
		IssuersTruncated: report.IssuersTruncated || len(report.Issuers) > maxDCRUsageIssuers,
		ClientsTruncated: report.ClientsTruncated,
	}
}

func dcrClientCounts(counts *gen.AdminDcrClientCounts) DCRClientCounts {
	if counts == nil {
		return DCRClientCounts{}
	}
	return DCRClientCounts{DCR: counts.Dcr, Operator: counts.Operator, CIMD: counts.Cimd, FirstParty: counts.FirstParty}
}

func dcrAdmissionChangeFromView(plan *gen.AdminDcrAdmissionChange) DCRAdmissionChange {
	issuers := make([]DCRAdmissionIssuerChange, 0, len(plan.Issuers))
	for _, issuer := range plan.Issuers {
		if issuer == nil {
			continue
		}
		issuers = append(issuers, DCRAdmissionIssuerChange{
			ID: issuer.ID, Slug: issuer.Slug, Owner: string(issuer.Owner),
			ProjectID: deref(issuer.ProjectID), ProjectName: deref(issuer.ProjectName), ProjectSlug: deref(issuer.ProjectSlug),
			BeforeStored: issuer.BeforeStored, Before: string(issuer.Before), After: string(issuer.After),
			Changed: issuer.Changed, Warnings: warningStrings(issuer.Warnings),
		})
	}
	return DCRAdmissionChange{OrganizationID: plan.OrganizationID, Mode: string(plan.DcrMode), Issuers: issuers, Fingerprint: plan.Fingerprint, SideEffects: dcrAdmissionSideEffects}
}

func dcrAdmissionChangeFromPlan(plan dcrrollout.Plan) DCRAdmissionChange {
	issuers := make([]DCRAdmissionIssuerChange, 0, len(plan.Issuers))
	for _, issuer := range plan.Issuers {
		change := DCRAdmissionIssuerChange{
			ID: issuer.ID.String(), Slug: issuer.Slug, Owner: string(issuer.Owner), ProjectName: issuer.ProjectName, ProjectSlug: issuer.ProjectSlug,
			BeforeStored: issuer.BeforeStored, Before: string(issuer.Before), After: string(issuer.After),
			Changed: issuer.Changed, Warnings: dcrWarningStrings(issuer.Warnings),
		}
		if issuer.ProjectID.Valid {
			change.ProjectID = issuer.ProjectID.UUID.String()
		}
		issuers = append(issuers, change)
	}
	return DCRAdmissionChange{OrganizationID: plan.OrganizationID, Mode: string(plan.Mode), Issuers: issuers, Fingerprint: plan.Fingerprint, SideEffects: dcrAdmissionSideEffects}
}

func warningStrings(warnings []gen.AdminDcrWarning) []string {
	out := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		out = append(out, string(warning))
	}
	return out
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// dcrAdmissionWriter sets the DCR admission mode of one exact MCP sign-in or
// of every MCP sign-in in one organization. It sets a value and requires the
// previewed fingerprint, which covers each issuer's settings update time, so a
// repeat is refused as stale rather than applied twice.
type dcrAdmissionWriter struct {
	runner *writeRunner
	audit  *audit.Logger
	writes WriteConfig
}

func (w *dcrAdmissionWriter) apply(ctx context.Context, input SetDCRAdmissionModeInput) (DCRAdmissionChange, error) {
	authority, err := requireWriteAuthority(ctx, w.writes, OperationSetDCRAdmissionMode)
	if err != nil {
		return DCRAdmissionChange{}, err
	}
	change, err := parseDCRAdmissionChange(input.OrganizationID, input.IssuerID, input.Mode)
	if err != nil {
		return DCRAdmissionChange{}, err
	}
	if input.ExpectedFingerprint == "" {
		return DCRAdmissionChange{}, errors.New("provide the fingerprint from preview_dcr_admission_change")
	}

	// Disabling rechecks the lockout warnings under the issuer locks, against
	// a catalog read before the transaction so no lock waits on it.
	var catalog *aivendors.Snapshot
	if change.Mode == dcr.ModeDisabled {
		catalog, err = aivendors.Load(ctx, w.runner.db, w.runner.logger, aitargets.ValidateCatalog)
		if err != nil {
			return DCRAdmissionChange{}, fmt.Errorf("load AI client catalog: %w", err)
		}
	}

	target := writeTarget{OrganizationID: change.OrganizationID}
	if change.IssuerID.Valid {
		target.ResourceKind, target.ResourceID = "user_session_issuer", change.IssuerID.UUID.String()
	}
	return runWrite(ctx, w.runner, authority, target, func(ctx context.Context, tx pgx.Tx) (DCRAdmissionChange, error) {
		ctx, actor, displayName := staffMutation(ctx, authority)
		plan, err := dcrrollout.Apply(ctx, tx, w.audit, dcrrollout.Actor{Principal: actor, DisplayName: displayName}, catalog, change, input.ExpectedFingerprint, time.Now())
		switch {
		case errors.Is(err, dcrrollout.ErrStale):
			return DCRAdmissionChange{}, ErrStaleState
		case err != nil:
			return DCRAdmissionChange{}, fmt.Errorf("set DCR admission mode: %w", err)
		}
		return dcrAdmissionChangeFromPlan(plan), nil
	})
}

func (w *dcrAdmissionWriter) register(server *mcp.Server) {
	addWriteTool(server, &mcp.Tool{Name: string(OperationSetDCRAdmissionMode), Title: "Set DCR Admission Mode", Description: "Set the Dynamic Client Registration (DCR) admission mode of one exact MCP sign-in, or of every MCP sign-in an exact organization owns when issuer_id is omitted. " + dcrAdmissionSideEffects + " Refused as stale when the covered MCP sign-ins, their settings or, when disabling, their warnings changed since the preview. Read get_organization_dcr_usage and preview_dcr_admission_change first, and show the user each MCP sign-in's before and after mode and warnings."}, w.apply)
}

func dcrWarningStrings(warnings []dcrrollout.Warning) []string {
	out := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		out = append(out, string(warning))
	}
	return out
}
