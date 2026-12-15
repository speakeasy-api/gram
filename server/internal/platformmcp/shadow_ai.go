package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	accessgen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/conv"
)

var (
	// ErrShadowAIInvalid marks an argument the caller can correct itself, such
	// as a category outside the scan library's vocabulary. It is kept apart
	// from ErrShadowAIUnavailable so a mistyped argument is not reported as the
	// whole feature being switched off: the caller should fix the argument and
	// retry, not conclude Shadow AI is unavailable to this organization.
	ErrShadowAIInvalid     = errors.New("invalid platform mcp shadow ai request")
	ErrShadowAIUnavailable = errors.New("platform mcp shadow ai unavailable")
)

const shadowAIFeature = "shadow_ai"

// shadowAIDetectionReader is the access service's trusted-caller seam for the
// Shadow AI inventory.
type shadowAIDetectionReader interface {
	ReadAIDetections(context.Context, *aivendors.Snapshot, access.AIDetectionsReadInput) (*accessgen.ListAIDetectionsResult, error)
}

// shadowAILibraryReader loads the organization's served scan-target library:
// Speakeasy's built-ins overlaid with whatever the organization changed.
type shadowAILibraryReader interface {
	LoadLibrary(context.Context, *aivendors.Snapshot, string) (*aitargets.OrganizationList, error)
}

// PostgresShadowAILibrary reads the library from the agent tables, where
// Overlay composes it per read — no snapshot to go stale against the defaults.
type PostgresShadowAILibrary struct {
	queries *agentrepo.Queries
}

func NewPostgresShadowAILibrary(queries *agentrepo.Queries) *PostgresShadowAILibrary {
	return &PostgresShadowAILibrary{queries: queries}
}

func (l *PostgresShadowAILibrary) LoadLibrary(ctx context.Context, catalog *aivendors.Snapshot, organizationID string) (*aitargets.OrganizationList, error) {
	if l == nil || l.queries == nil {
		return nil, ErrShadowAIUnavailable
	}
	list, err := aitargets.LoadOrganizationList(ctx, l.queries, organizationID, catalog)
	if err != nil {
		return nil, fmt.Errorf("load ai scan library: %w", err)
	}
	return list, nil
}

// ShadowAIService serves Shadow AI reads: what enrolled devices detected,
// the people and device evidence behind a detection, and what agents probe for. Organization-scoped, because a
// detection belongs to a device and a person rather than to a project.
type ShadowAIService struct {
	detections shadowAIDetectionReader
	library    shadowAILibraryReader
	authorizer Authorizer
	budget     OperationBudget
}

func NewShadowAIService(detections shadowAIDetectionReader, library shadowAILibraryReader, authorizer Authorizer, budget OperationBudget) *ShadowAIService {
	if detections == nil || library == nil || authorizer == nil || !budget.valid() {
		return nil
	}
	return &ShadowAIService{detections: detections, library: library, authorizer: authorizer, budget: budget}
}

func (s *ShadowAIService) valid() bool {
	return s != nil && s.detections != nil && s.library != nil && s.authorizer != nil && s.budget.valid()
}

// admit rechecks org:admin live rather than trusting the session that
// installed the package: the dashboard withholds user and device counts below
// that grant, and this surface must not be the way around it.
func (s *ShadowAIService) admit(ctx context.Context, principal Principal) error {
	if !s.valid() || principal.OrganizationID == "" {
		return ErrShadowAIUnavailable
	}
	if err := s.authorizer.RequireLiveOrgAdmin(ctx, principal); err != nil {
		return fmt.Errorf("require live org admin for shadow ai: %w", err)
	}
	return s.budget.Allow(ctx, principal)
}

type ListShadowAIInventoryInput struct {
	Category string `json:"category,omitempty" jsonschema:"narrow to one kind of tool: harness, assistant or local_model; omit for all three"`
}

type ShadowAIToolSummary struct {
	TargetID    string `json:"target_id"`
	DisplayName string `json:"display_name"`
	Category    string `json:"category"`
	// State is the enforcement verdict: allowed, blocked or unreviewed. A
	// tool Speakeasy cannot recognize at the gateway reads unreviewed.
	State string `json:"state"`
	// Enforceable reports whether a decision about this tool reaches the
	// gateway, which needs a client ID metadata document. A tool with
	// catalog_status set is still recognized through its removed or disabled
	// documents while a decision is on file. Explains why a tool cannot leave
	// unreviewed.
	Enforceable bool `json:"enforceable"`
	// CatalogStatus is removed or documents_disabled when the Speakeasy
	// catalog no longer admits the tool but the organization's decision on it
	// still applies; it can be changed or cleared, not set anew.
	CatalogStatus string   `json:"catalog_status,omitempty"`
	Signals       []string `json:"signals"`
	UserCount     int64    `json:"user_count"`
	DeviceCount   int64    `json:"device_count"`
	LastSeen      string   `json:"last_seen"`
}

type ListShadowAIInventoryOutput struct {
	Tools []ShadowAIToolSummary `json:"tools"`
}

func (s *ShadowAIService) ListInventory(ctx context.Context, catalog *aivendors.Snapshot, principal Principal, input ListShadowAIInventoryInput) (ListShadowAIInventoryOutput, error) {
	if err := s.admit(ctx, principal); err != nil {
		return ListShadowAIInventoryOutput{}, err
	}
	// Validated here rather than left to the read: the access service rejects
	// an unknown category with a generic bad-request error, which the tool
	// would surface as a raw handler failure instead of the correctable
	// invalid-argument refusal ListLibrary gives for the same mistake.
	category := strings.TrimSpace(input.Category)
	if category != "" && !slices.Contains(aitargets.KnownCategories(), aitargets.Category(category)) {
		return ListShadowAIInventoryOutput{}, ErrShadowAIInvalid
	}
	result, err := s.detections.ReadAIDetections(ctx, catalog, access.AIDetectionsReadInput{
		OrganizationID: principal.OrganizationID,
		Category:       category,
	})
	if err != nil {
		return ListShadowAIInventoryOutput{}, fmt.Errorf("read shadow ai detections: %w", err)
	}
	tools := make([]ShadowAIToolSummary, 0, len(result.Detections))
	for _, detection := range result.Detections {
		if detection == nil {
			continue
		}
		summary := ShadowAIToolSummary{
			TargetID:      detection.TargetID,
			DisplayName:   detection.DisplayName,
			Category:      detection.Category,
			State:         "",
			Enforceable:   false,
			CatalogStatus: "",
			Signals:       detection.Signals,
			UserCount:     detection.UserCount,
			DeviceCount:   detection.DeviceCount,
			LastSeen:      detection.LastSeen,
		}
		if detection.Access != nil {
			summary.State = detection.Access.State
			summary.Enforceable = detection.Access.Enforceable
			summary.CatalogStatus = conv.PtrValOr(detection.Access.CatalogStatus, "")
		}
		tools = append(tools, summary)
	}
	return ListShadowAIInventoryOutput{Tools: tools}, nil
}

type ListAIScanLibraryInput struct {
	Category string `json:"category,omitempty" jsonschema:"narrow to one kind of target: harness, assistant or local_model; omit for all three"`
}

type AIScanTargetSummary struct {
	TargetID    string `json:"target_id"`
	DisplayName string `json:"display_name"`
	Category    string `json:"category"`
	// Origin is default for a target Speakeasy ships or organization for one
	// this organization added.
	Origin string `json:"origin"`
	// Scanned reports whether device agents probe for the target. False only
	// for a built-in listed for its decision alone.
	Scanned bool `json:"scanned"`
	// Blockable reports whether a gateway block on the target is enforced,
	// which needs a client ID metadata document. A target with
	// catalog_status set is still recognized through its removed or disabled
	// documents while a decision is on file.
	Blockable bool `json:"blockable"`
	// State is the enforcement verdict: allowed, blocked or unreviewed. A
	// target that is not blockable always reads unreviewed, whatever was
	// recorded about it.
	State string `json:"state"`
	// CatalogStatus is removed or documents_disabled when the Speakeasy
	// catalog no longer admits the target but the organization's decision on
	// it still applies.
	CatalogStatus string `json:"catalog_status,omitempty"`
	// Decision is the organization's effective decision behind state:
	// unreviewed, approved or blocked.
	Decision string `json:"decision"`
	// Rationale is why the decision was made, when an admin gave a reason.
	Rationale string `json:"rationale,omitempty"`
}

type ListAIScanLibraryOutput struct {
	// LibraryVersion is what agents echo back once they have this list.
	LibraryVersion int64                 `json:"library_version"`
	Targets        []AIScanTargetSummary `json:"targets"`
}

func (s *ShadowAIService) ListLibrary(ctx context.Context, catalog *aivendors.Snapshot, principal Principal, input ListAIScanLibraryInput) (ListAIScanLibraryOutput, error) {
	if err := s.admit(ctx, principal); err != nil {
		return ListAIScanLibraryOutput{}, err
	}
	category := strings.TrimSpace(input.Category)
	if category != "" && !slices.Contains(aitargets.KnownCategories(), aitargets.Category(category)) {
		return ListAIScanLibraryOutput{}, ErrShadowAIInvalid
	}
	list, err := s.library.LoadLibrary(ctx, catalog, principal.OrganizationID)
	if err != nil {
		return ListAIScanLibraryOutput{}, fmt.Errorf("read ai scan library: %w", err)
	}
	targets := make([]AIScanTargetSummary, 0, len(list.Entries))
	for _, entry := range list.Entries {
		if category != "" && string(entry.Category) != category {
			continue
		}
		access := aitargets.SummarizeAccess(entry)
		_, scanned := list.Snapshot.ByID(entry.ID)
		targets = append(targets, AIScanTargetSummary{
			TargetID:      entry.ID,
			DisplayName:   entry.DisplayName,
			Category:      string(entry.Category),
			Origin:        string(entry.Source),
			Scanned:       scanned,
			Blockable:     access.Enforceable,
			State:         string(access.State),
			CatalogStatus: string(access.Catalog),
			Decision:      string(access.Decision),
			Rationale:     access.Record.Rationale,
		})
	}
	return ListAIScanLibraryOutput{LibraryVersion: int64(list.Snapshot.ListVersion), Targets: targets}, nil
}
