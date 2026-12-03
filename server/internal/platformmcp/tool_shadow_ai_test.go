package platformmcp

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	accessgen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/access"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
)

type stubDetectionReader struct {
	lastCatalog *aivendors.Snapshot
	lastInput   access.AIDetectionsReadInput
	result      *accessgen.ListAIDetectionsResult
}

func (s *stubDetectionReader) ReadAIDetections(_ context.Context, catalog *aivendors.Snapshot, input access.AIDetectionsReadInput) (*accessgen.ListAIDetectionsResult, error) {
	s.lastCatalog = catalog
	s.lastInput = input
	return s.result, nil
}

type stubLibraryReader struct {
	lastCatalog *aivendors.Snapshot
	list        *aitargets.OrganizationList
}

func (s *stubLibraryReader) LoadLibrary(_ context.Context, catalog *aivendors.Snapshot, _ string) (*aitargets.OrganizationList, error) {
	s.lastCatalog = catalog
	return s.list, nil
}

type stubAuthorizer struct{ err error }

func (s stubAuthorizer) PrepareExternalContext(ctx context.Context, principal Principal) (context.Context, error) {
	return contextWithPrincipal(ctx, principal), s.err
}

func (s stubAuthorizer) AuthorizeExternalCall(context.Context, Principal, ExternalAuthorization) error {
	return s.err
}

func (s stubAuthorizer) RequireLiveMembership(context.Context, Principal) error { return s.err }
func (s stubAuthorizer) RequireLiveOrgAdmin(context.Context, Principal) error   { return s.err }

func allowingBudget() OperationBudget {
	allow := func() Limiter { return &recordingOperationLimiter{result: ratelimit.Result{Allowed: true}} }
	return OperationBudget{Connection: allow(), Organization: allow()}
}

func shadowAIPrincipal() Principal {
	return Principal{UserID: "user_1", OrganizationID: "org_1", ConnectionID: "conn_1", Generation: "g1", ClientID: "client_1", Surface: SurfacePlatformMCP}
}

func TestShadowAIListInventoryProjectsTheAccessVerdict(t *testing.T) {
	t.Parallel()

	detections := &stubDetectionReader{result: &accessgen.ListAIDetectionsResult{Detections: []*accessgen.AIDetection{{
		TargetID:    "codex",
		DisplayName: "Codex",
		Category:    "harness",
		Signals:     []string{"installed"},
		UserCount:   3,
		DeviceCount: 4,
		LastSeen:    "2026-09-11T00:00:00Z",
		Access:      &types.AIToolAccessSummary{State: "blocked", Enforceable: true},
	}}}}
	service := NewShadowAIService(detections, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	require.NotNil(t, service)

	catalog := aivendors.NewSnapshot(aivendors.Products())
	out, err := service.ListInventory(t.Context(), catalog, shadowAIPrincipal(), ListShadowAIInventoryInput{Category: "harness"})
	require.NoError(t, err)
	require.Same(t, catalog, detections.lastCatalog)
	require.Len(t, out.Tools, 1)
	require.Equal(t, "codex", out.Tools[0].TargetID)
	require.Equal(t, "blocked", out.Tools[0].State)
	require.True(t, out.Tools[0].Enforceable)
	require.EqualValues(t, 3, out.Tools[0].UserCount)

	require.Equal(t, "org_1", detections.lastInput.OrganizationID)
	require.Equal(t, "harness", detections.lastInput.Category)
}

// The dashboard withholds per-tool user and device counts below org:admin, so
// this surface must refuse rather than become the way around that.
func TestShadowAIRefusesWithoutLiveOrgAdmin(t *testing.T) {
	t.Parallel()

	denied := errors.New("forbidden")
	service := NewShadowAIService(&stubDetectionReader{}, &stubLibraryReader{}, stubAuthorizer{err: denied}, allowingBudget())
	require.NotNil(t, service)

	_, err := service.ListInventory(t.Context(), aivendors.CompiledSnapshot(), shadowAIPrincipal(), ListShadowAIInventoryInput{})
	require.ErrorIs(t, err, denied)

	_, err = service.ListLibrary(t.Context(), aivendors.CompiledSnapshot(), shadowAIPrincipal(), ListAIScanLibraryInput{})
	require.ErrorIs(t, err, denied)
}

func TestShadowAIListLibraryReportsOriginAndBlockability(t *testing.T) {
	t.Parallel()

	blockable := aitargets.ZeroTarget()
	blockable.ID = "codex"
	blockable.DisplayName = "Codex"
	blockable.Category = aitargets.CategoryHarness
	blockable.GatewayClient.OAuthClientIDs = []string{"https://chatgpt.com/oauth/codex/client.json"}

	inert := aitargets.ZeroTarget()
	inert.ID = "acme-tool"
	inert.DisplayName = "Acme Tool"
	inert.Category = aitargets.CategoryHarness

	list := &aitargets.OrganizationList{
		Entries: []aitargets.Entry{
			{Target: blockable, Source: aitargets.SourceDefault, Decision: aitargets.DecisionRecord{TargetID: "codex", Decision: aitargets.DecisionBlocked, Rationale: "not approved"}},
			{Target: inert, Source: aitargets.SourceOrganization, Decision: aitargets.DecisionRecord{TargetID: "acme-tool", Decision: aitargets.DecisionBlocked, Rationale: "recorded but inert"}},
		},
		Snapshot: aitargets.NewSnapshot(7, nil),
	}
	library := &stubLibraryReader{list: list}
	service := NewShadowAIService(&stubDetectionReader{}, library, stubAuthorizer{}, allowingBudget())
	require.NotNil(t, service)

	catalog := aivendors.NewSnapshot(aivendors.Products())
	out, err := service.ListLibrary(t.Context(), catalog, shadowAIPrincipal(), ListAIScanLibraryInput{})
	require.NoError(t, err)
	require.Same(t, catalog, library.lastCatalog)
	require.EqualValues(t, 7, out.LibraryVersion)
	require.Len(t, out.Targets, 2)

	// ListLibrary preserves entry order, so the two entries can be checked
	// positionally: the built-in first, the organization's own addition second.
	require.Equal(t, "codex", out.Targets[0].TargetID)
	require.Equal(t, "default", out.Targets[0].Origin, "a target Speakeasy ships reports as a default")
	require.True(t, out.Targets[0].Blockable, "a target publishing a CIMD document can be blocked at the gateway")
	require.Equal(t, "blocked", out.Targets[0].State, "the recorded block is in force")
	require.Equal(t, "blocked", out.Targets[0].Decision)
	require.Equal(t, "not approved", out.Targets[0].Rationale)
	require.Equal(t, "acme-tool", out.Targets[1].TargetID)
	require.Equal(t, "organization", out.Targets[1].Origin, "one this organization added reports as its own")
	require.False(t, out.Targets[1].Blockable, "one publishing none cannot")
	require.Equal(t, "unreviewed", out.Targets[1].State, "a decision nothing can enforce is projected as unreviewed")
	require.Equal(t, "unreviewed", out.Targets[1].Decision)
	require.Empty(t, out.Targets[1].Rationale)
}

// A category the library does not use is the caller's mistake to correct, so it
// must not come back as the feature being switched off for the organization.
func TestShadowAIListLibraryRejectsUnknownCategory(t *testing.T) {
	t.Parallel()

	service := NewShadowAIService(&stubDetectionReader{}, &stubLibraryReader{list: &aitargets.OrganizationList{}}, stubAuthorizer{}, allowingBudget())
	require.NotNil(t, service)

	_, err := service.ListLibrary(t.Context(), aivendors.CompiledSnapshot(), shadowAIPrincipal(), ListAIScanLibraryInput{Category: "not-a-category"})
	require.ErrorIs(t, err, ErrShadowAIInvalid)
	require.NotErrorIs(t, err, ErrShadowAIUnavailable)
}

func TestShadowAIServiceRequiresEveryDependency(t *testing.T) {
	t.Parallel()

	require.Nil(t, NewShadowAIService(nil, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget()))
	require.Nil(t, NewShadowAIService(&stubDetectionReader{}, nil, stubAuthorizer{}, allowingBudget()))
	require.Nil(t, NewShadowAIService(&stubDetectionReader{}, &stubLibraryReader{}, nil, allowingBudget()))
	require.Nil(t, NewShadowAIService(&stubDetectionReader{}, &stubLibraryReader{}, stubAuthorizer{}, OperationBudget{}))
}

// TestShadowAIListInventoryProjectsTheUnenforceableHalf covers the distinction the
// feature exists to make. A tool publishing no client ID metadata document
// reads unreviewed because no decision about it can be enforced, and a
// detection may carry no access summary at all. Both must project as
// unreviewed with enforceable false, and the earlier test only pinned the
// blocked-and-enforceable half.
func TestShadowAIListInventoryProjectsTheUnenforceableHalf(t *testing.T) {
	t.Parallel()

	detections := &stubDetectionReader{result: &accessgen.ListAIDetectionsResult{Detections: []*accessgen.AIDetection{
		{
			TargetID:    "unreviewed-but-enforceable",
			DisplayName: "Reviewable",
			Category:    "assistant",
			Signals:     []string{"running"},
			Access:      &types.AIToolAccessSummary{State: "unreviewed", Enforceable: true},
		},
		{
			// The headline case: it reads unreviewed BECAUSE no decision about
			// it could be enforced, not because nobody has looked at it. A
			// caller has to be able to tell this apart from the row above,
			// and enforceable is the only field that says which it is.
			TargetID:    "unreviewed-because-unenforceable",
			DisplayName: "Not blockable",
			Category:    "harness",
			Signals:     []string{"installed"},
			Access:      &types.AIToolAccessSummary{State: "unreviewed", Enforceable: false},
		},
		{
			TargetID:    "no-summary-at-all",
			DisplayName: "Unknown",
			Category:    "local_model",
			Signals:     []string{"installed"},
			Access:      nil,
		},
	}}}
	service := NewShadowAIService(detections, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	require.NotNil(t, service)

	out, err := service.ListInventory(t.Context(), aivendors.CompiledSnapshot(), shadowAIPrincipal(), ListShadowAIInventoryInput{})
	require.NoError(t, err)
	require.Len(t, out.Tools, 3)

	require.Equal(t, "unreviewed", out.Tools[0].State)
	require.True(t, out.Tools[0].Enforceable, "nobody has decided, but a decision could be enforced")

	require.Equal(t, "unreviewed", out.Tools[1].State, "a tool publishing no document always reads unreviewed")
	require.False(t, out.Tools[1].Enforceable, "and enforceable is what says why")

	require.Empty(t, out.Tools[2].State, "a detection with no summary carries no state")
	require.False(t, out.Tools[2].Enforceable, "and nothing about it can be enforced")

	// The two unreviewed rows differ only in enforceable, which is the whole
	// distinction the feature exists to draw.
	require.Equal(t, out.Tools[0].State, out.Tools[1].State)
	require.NotEqual(t, out.Tools[0].Enforceable, out.Tools[1].Enforceable)
}

// TestShadowAIListInventoryRejectsUnknownCategory: an unknown category is a
// mistake the caller can correct, so it must reach the invalid-argument
// refusal rather than fall through to the read and surface as a raw handler
// error. ListLibrary already behaved this way; ListInventory did not.
func TestShadowAIListInventoryRejectsUnknownCategory(t *testing.T) {
	t.Parallel()

	detections := &stubDetectionReader{result: &accessgen.ListAIDetectionsResult{Detections: nil}}
	service := NewShadowAIService(detections, &stubLibraryReader{}, stubAuthorizer{}, allowingBudget())
	require.NotNil(t, service)

	_, err := service.ListInventory(t.Context(), aivendors.CompiledSnapshot(), shadowAIPrincipal(), ListShadowAIInventoryInput{Category: "not-a-category"})
	require.ErrorIs(t, err, ErrShadowAIInvalid)
	require.NotErrorIs(t, err, ErrShadowAIUnavailable, "the service is configured; only the argument is wrong")
	require.Empty(t, detections.lastInput.OrganizationID, "the read must not run for an argument that cannot be valid")
}

func TestShadowAIReadToolsShowABlockThatOutlivesTheCatalog(t *testing.T) {
	t.Parallel()

	removed := aitargets.ZeroTarget()
	removed.ID = "zed"
	removed.DisplayName = "Zed"
	disabled := aitargets.ZeroTarget()
	disabled.ID = "goose"
	disabled.DisplayName = "Goose"
	disabled.Signatures.Binaries = []string{"goose"}
	list := &aitargets.OrganizationList{
		Entries: []aitargets.Entry{
			{Target: disabled, Source: aitargets.SourceDefault, Customized: true, Catalog: aitargets.CatalogDocumentsDisabled, Decision: aitargets.DecisionRecord{TargetID: "goose", Decision: aitargets.DecisionBlocked}},
			{Target: removed, Source: aitargets.SourceDefault, Customized: true, Catalog: aitargets.CatalogRemoved, Decision: aitargets.DecisionRecord{TargetID: "zed", Decision: aitargets.DecisionBlocked}},
		},
		Snapshot: aitargets.NewSnapshot(7, []aitargets.Target{disabled}),
	}
	detections := &stubDetectionReader{result: &accessgen.ListAIDetectionsResult{Detections: []*accessgen.AIDetection{{
		TargetID: "zed", DisplayName: "Zed", Category: "harness",
		Access: &types.AIToolAccessSummary{State: "blocked", Decision: "blocked", Enforceable: true, CatalogStatus: new("removed")},
	}}}}
	service := NewShadowAIService(detections, &stubLibraryReader{list: list}, stubAuthorizer{}, allowingBudget())
	require.NotNil(t, service)

	library, err := service.ListLibrary(t.Context(), aivendors.CompiledSnapshot(), shadowAIPrincipal(), ListAIScanLibraryInput{})
	require.NoError(t, err)
	require.Len(t, library.Targets, 2)
	require.Equal(t, "documents_disabled", library.Targets[0].CatalogStatus)
	require.True(t, library.Targets[0].Scanned, "devices still probe for a documents_disabled target with signatures")
	require.Equal(t, "blocked", library.Targets[1].State)
	require.True(t, library.Targets[1].Blockable)
	require.Equal(t, "removed", library.Targets[1].CatalogStatus)
	require.False(t, library.Targets[1].Scanned, "listed only for its decision")

	inventory, err := service.ListInventory(t.Context(), aivendors.CompiledSnapshot(), shadowAIPrincipal(), ListShadowAIInventoryInput{})
	require.NoError(t, err)
	require.Len(t, inventory.Tools, 1)
	require.Equal(t, "blocked", inventory.Tools[0].State)
	require.Equal(t, "removed", inventory.Tools[0].CatalogStatus)
}
