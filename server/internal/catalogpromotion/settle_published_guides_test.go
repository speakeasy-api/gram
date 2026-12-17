package catalogpromotion

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/catalogpromotion/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	projectrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/setupguides"
	delivery "github.com/speakeasy-api/gram/server/internal/thirdparty/catalogpromotion"
)

// repositoryDelivery is a recording delivery client that names the guide
// repository it delivers to, as the real clients do.
type repositoryDelivery struct {
	*recordingDelivery
	repository string
}

func (r repositoryDelivery) GuideRepository() string { return r.repository }

// promotedCandidate returns the one promoted request, ignoring unpromoted
// sources the fixture also seeds.
func promotedCandidate(t *testing.T, f promotionFixture) Candidate {
	t.Helper()
	rows, _, err := f.service.ListCandidates(t.Context(), "", 10, "promoted")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	return rows[0]
}

// parkUnconfigured promotes the fixture while guide delivery to repository
// has no credentials, so the request stops at docs_not_configured.
func parkUnconfigured(t *testing.T, f promotionFixture, repository string) *recordingDelivery {
	t.Helper()
	r := &recordingDelivery{err: delivery.ErrNotConfigured}
	f.service.delivery = repositoryDelivery{recordingDelivery: r, repository: repository}
	_, err := f.promote(t)
	require.NoError(t, err)
	require.Error(t, f.service.Dispatch(t.Context()))
	requireStillParked(t, f, r)
	return r
}

func requireStillParked(t *testing.T, f promotionFixture, r *recordingDelivery) {
	t.Helper()
	candidate := promotedCandidate(t, f)
	require.Equal(t, "needs_attention", candidate.DocsStatus)
	require.Equal(t, "docs_not_configured", candidate.DeliveryError)
	require.True(t, candidate.DocsRetryAllowed)
	require.Len(t, r.guides, 1, "settling must not request, retry or replay the guide")
}

func TestDispatchSettlesUnconfiguredRequestWhoseGuideShipped(t *testing.T) {
	t.Parallel()
	_, ok := setupguides.Lookup("slack")
	require.True(t, ok, "the pinned export must ship the slack guide")
	f := newPromotionFixture(t)
	f.request.Public.DocsSlug = "slack"
	r := parkUnconfigured(t, f, delivery.DefaultGitHubRepository)

	require.NoError(t, f.service.Dispatch(t.Context()))
	candidate := promotedCandidate(t, f)
	require.Equal(t, "existing_guide", candidate.DocsStatus)
	require.Equal(t, "https://github.com/speakeasy-api/mcp-setup-docs/tree/HEAD/guides/slack", candidate.DocsURL)
	require.NotEmpty(t, candidate.DocsQueuedAt)
	require.Empty(t, candidate.DeliveryError)
	require.False(t, candidate.DocsRetryAllowed)
	require.Len(t, r.guides, 1, "settling must not request, retry or replay the guide")
	status, err := f.service.Status(t.Context())
	require.NoError(t, err)
	require.Zero(t, status.NeedsAttention)
	require.Zero(t, status.PendingDocs)

	require.NoError(t, f.service.Dispatch(t.Context()))
	require.Len(t, r.guides, 1, "an existing guide is a final outcome")
}

func TestDispatchKeepsUnconfiguredRequestWithoutShippedGuide(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	r := parkUnconfigured(t, f, delivery.DefaultGitHubRepository)

	require.NoError(t, f.service.Dispatch(t.Context()))
	requireStillParked(t, f, r)
}

// Staff can see a suggested guide for an endpoint and still choose a new slug,
// so an endpoint match alone never closes the request.
func TestDispatchDoesNotSettleByEndpointAlone(t *testing.T) {
	t.Parallel()
	guide, ok := setupguides.ForEndpoint("https://mcp.slack.com/mcp")
	require.True(t, ok, "the pinned export must document the slack endpoint")
	f := newPromotionFixture(t)
	project, err := projectrepo.New(f.db).CreateProject(t.Context(), projectrepo.CreateProjectParams{Name: "Synthetic documented", Slug: "synthetic-documented", OrganizationID: f.target.OrganizationID})
	require.NoError(t, err)
	source, err := repo.New(f.db).SeedPromotionSourceFixture(t.Context(), repo.SeedPromotionSourceFixtureParams{ProjectID: project.ID, Url: "https://mcp.slack.com/mcp", CreatedAt: conv.ToPGTimestamptz(f.health.now.Add(-7 * 24 * time.Hour))})
	require.NoError(t, err)
	f.target = Target{OrganizationID: f.target.OrganizationID, ProjectID: project.ID, MCPServerID: source}
	current, err := f.service.GetCandidate(t.Context(), f.target)
	require.NoError(t, err)
	f.request.Target = f.target
	f.request.SourceRevision = current.SourceRevision
	f.request.CurationRevision = current.CurationRevision
	f.request.Public.URL = "https://mcp.slack.com/mcp"
	require.NotEqual(t, guide.Slug, f.request.Public.DocsSlug)
	r := parkUnconfigured(t, f, delivery.DefaultGitHubRepository)

	require.NoError(t, f.service.Dispatch(t.Context()))
	requireStillParked(t, f, r)
}

// The embedded export comes from the default guide repository, so it says
// nothing about a guide in a different configured repository.
func TestDispatchDoesNotSettleForAnotherGuideRepository(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	f.request.Public.DocsSlug = "slack"
	r := parkUnconfigured(t, f, "example/custom-guides")

	require.NoError(t, f.service.Dispatch(t.Context()))
	requireStillParked(t, f, r)
}

func TestDispatchDoesNotSettleWithoutKnownGuideRepository(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	f.request.Public.DocsSlug = "slack"
	r := &recordingDelivery{err: delivery.ErrNotConfigured}
	f.service.delivery = r
	_, err := f.promote(t)
	require.NoError(t, err)
	require.Error(t, f.service.Dispatch(t.Context()))

	require.NoError(t, f.service.Dispatch(t.Context()))
	requireStillParked(t, f, r)
}

func TestDispatchKeepsOtherParkedFailuresForStaff(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	f.request.Public.DocsSlug = "slack"
	r := &recordingDelivery{err: &delivery.DeliveryError{Kind: delivery.ErrorPermanent, Code: "marker_conflict"}}
	f.service.delivery = repositoryDelivery{recordingDelivery: r, repository: delivery.DefaultGitHubRepository}
	_, err := f.promote(t)
	require.NoError(t, err)
	require.Error(t, f.service.Dispatch(t.Context()))

	require.NoError(t, f.service.Dispatch(t.Context()))
	candidate := promotedCandidate(t, f)
	require.Equal(t, "needs_attention", candidate.DocsStatus)
	require.Equal(t, "docs_permanent", candidate.DeliveryError)
	require.Len(t, r.guides, 1)
}

func TestSettleDocsWithPublishedGuideRequiresCurrentRevision(t *testing.T) {
	t.Parallel()
	f := newPromotionFixture(t)
	f.request.Public.DocsSlug = "slack"
	parkUnconfigured(t, f, "example/custom-guides")
	row := promotionRow(t, f, promotedCandidate(t, f))

	written, err := repo.New(f.db).SettleDocsWithPublishedGuide(t.Context(), repo.SettleDocsWithPublishedGuideParams{
		DocsUrl:      publishedGuideURL("slack"),
		Now:          conv.ToPGTimestamptz(f.service.now()),
		ID:           row.ID,
		ProjectID:    row.ProjectID,
		DocsRevision: uuid.New(),
	})
	require.NoError(t, err)
	require.Zero(t, written, "a request changed since it was read stays as it is")
	require.Equal(t, "needs_attention", promotedCandidate(t, f).DocsStatus)
}

func TestDisabledDeliveryNamesItsGuideRepository(t *testing.T) {
	t.Parallel()
	for configured, want := range map[string]string{"": delivery.DefaultGitHubRepository, "example/custom-guides": "example/custom-guides"} {
		client := delivery.New(nil, delivery.Config{GitHubTokens: nil, GitHubRepository: configured})
		named, ok := client.(guideRepository)
		require.True(t, ok)
		require.Equal(t, want, named.GuideRepository())
	}
}
