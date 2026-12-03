package openrouter

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	orgRepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/partition"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/federation"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter/repo"
	trialsRepo "github.com/speakeasy-api/gram/server/internal/trials/repo"
)

// The trial cap and the enterprise tier amount are literals on purpose.
// Asserting against the production constants would make these tests pass for
// any value of them, and the value is what this suite exists to pin.
const (
	wantTrialLimit      = 50
	wantEnterpriseLimit = 100
)

// trialCapFixture provisions through federated access tokens, so each
// organization's first request creates its row under the limit its lifecycle
// state is entitled to.
type trialCapFixture struct {
	// provisioner is federated for both key types against the cloned
	// database.
	provisioner *OpenRouter

	// conn is the cloned database the fixture seeded its organizations into.
	conn *pgxpool.Pool

	// orgID names the organization seeded at construction, which sits on the
	// enterprise tier and holds no trial row.
	orgID string
}

// rowLimits returns the monthly limit of each organization's row of keyType,
// in the order given.
func (f *trialCapFixture) rowLimits(t *testing.T, keyType KeyType, orgIDs ...string) []float64 {
	t.Helper()

	limits := make([]float64, 0, len(orgIDs))
	for _, orgID := range orgIDs {
		row, err := repo.New(f.conn).GetOpenRouterAPIKey(t.Context(), repo.GetOpenRouterAPIKeyParams{OrganizationID: orgID, KeyType: string(keyType)})
		require.NoError(t, err)
		limits = append(limits, float64(row.MonthlyCredits))
	}
	return limits
}

// newTrialCapFixture seeds an enterprise-tier organization with no trial. A
// caller that wants a trial inserts the row itself, so each test states the
// lifecycle state it exercises.
func newTrialCapFixture(t *testing.T) *trialCapFixture {
	t.Helper()

	conn, err := infra.CloneTestDatabase(t, "ortrialcap")
	require.NoError(t, err)

	guardianPolicy, err := guardian.NewUnsafePolicy(testenv.NewTracerProvider(t), []string{})
	require.NoError(t, err)

	provisioner := New(testenv.NewLogger(t), testenv.NewTracerProvider(t), guardianPolicy, conn, "test", partition.US, nil, nil, staff.Organization{},
		WithFederation(newTestFederation(t, federation.PolicyIDs{Inference: "policy-chat", InferenceInternal: "policy-internal", ManagementRead: ""})))

	return &trialCapFixture{
		provisioner: provisioner,
		conn:        conn,
		orgID:       seedOrg(t, conn),
	}
}

// seedOrg adds an enterprise-tier organization with no trial row. A test that
// covers several lifecycle states calls it once per state.
func seedOrg(t *testing.T, conn *pgxpool.Pool) string {
	t.Helper()

	ctx := t.Context()
	orgID := "org-" + uuid.NewString()[:8]
	queries := orgRepo.New(conn)

	_, err := queries.UpsertOrganizationMetadata(ctx, orgRepo.UpsertOrganizationMetadataParams{
		ID:          orgID,
		Name:        "Trial Cap Org",
		Slug:        orgID,
		WorkosID:    pgtype.Text{String: "", Valid: false},
		Whitelisted: pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)

	// Arming a trial sets the enterprise tier, so a trial organization and a
	// paying enterprise customer are indistinguishable by account type alone.
	require.NoError(t, queries.SetAccountType(ctx, orgRepo.SetAccountTypeParams{
		ID:              orgID,
		GramAccountType: string(billing.TierEnterprise),
	}))

	return orgID
}

// insertTrial adds a trial row in the lifecycle state the caller names.
func insertTrial(t *testing.T, conn *pgxpool.Pool, orgID string, endsAt time.Time, convertedAt, demotedAt *time.Time) {
	t.Helper()

	require.NoError(t, trialsRepo.New(conn).InsertTrialFixture(t.Context(), trialsRepo.InsertTrialFixtureParams{
		OrganizationID: orgID,
		Tier:           "enterprise",
		CreatedAt:      conv.ToPGTimestamptz(time.Now().UTC().Add(-24 * time.Hour)),
		EndsAt:         conv.ToPGTimestamptz(endsAt),
		ConvertedAt:    conv.PtrToPGTimestamptz(convertedAt),
		DemotedAt:      conv.PtrToPGTimestamptz(demotedAt),
	}))
}

// TestProvisionAPIKey_ActiveTrialCapsEveryKeyType pins the trial ceiling and
// its blast radius. An organization holds one key per type, so a cap that
// reached the chat key alone would leave the rest of its spend at the paid
// amount.
func TestProvisionAPIKey_ActiveTrialCapsEveryKeyType(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	fixture := newTrialCapFixture(t)
	insertTrial(t, fixture.conn, fixture.orgID, time.Now().UTC().Add(14*24*time.Hour), nil, nil)

	for _, keyType := range AllKeyTypes {
		_, err := fixture.provisioner.ProvisionAPIKey(ctx, fixture.orgID, keyType)
		require.NoError(t, err, "provisioning a %s key", keyType)
		require.Equal(t, []float64{wantTrialLimit}, fixture.rowLimits(t, keyType, fixture.orgID),
			"every key type an organization can hold must carry the trial cap")
	}
}

// TestProvisionAPIKey_PaidEnterpriseKeepsTierCap guards the other side of the
// trial ceiling: an enterprise customer with no trial row keeps the full
// account-type amount.
func TestProvisionAPIKey_PaidEnterpriseKeepsTierCap(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	fixture := newTrialCapFixture(t)

	_, err := fixture.provisioner.ProvisionAPIKey(ctx, fixture.orgID, KeyTypeChat)
	require.NoError(t, err)

	require.Equal(t, []float64{wantEnterpriseLimit}, fixture.rowLimits(t, KeyTypeChat, fixture.orgID))
}

// TestProvisionAPIKey_ExpiredUndemotedTrialKeepsTrialCap pins the window
// between ends_at and the demotion sweep. GetActiveTrial drops the row the
// instant the clock passes ends_at, but the organization is still trial-tier
// until the sweeper stamps demoted_at. A first-key mint in that window must
// carry the trial cap, not the enterprise amount the account type would
// otherwise grant.
func TestProvisionAPIKey_ExpiredUndemotedTrialKeepsTrialCap(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	fixture := newTrialCapFixture(t)
	insertTrial(t, fixture.conn, fixture.orgID, time.Now().UTC().Add(-time.Hour), nil, nil)

	_, err := fixture.provisioner.ProvisionAPIKey(ctx, fixture.orgID, KeyTypeChat)
	require.NoError(t, err)

	require.Equal(t, []float64{wantTrialLimit}, fixture.rowLimits(t, KeyTypeChat, fixture.orgID),
		"an expired, undemoted, unconverted trial must still carry the trial cap")
}

// TestProvisionAPIKey_InactiveTrialKeepsTierCap pins the two lifecycle states
// that end a trial. Each one must release the cap, because the organization
// has either paid or been demoted. A query that dropped either filter would
// cap a paying customer forever.
func TestProvisionAPIKey_InactiveTrialKeepsTierCap(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	fixture := newTrialCapFixture(t)

	now := time.Now().UTC()
	past := now.Add(-time.Hour)
	future := now.Add(14 * 24 * time.Hour)

	converted := seedOrg(t, fixture.conn)
	insertTrial(t, fixture.conn, converted, future, &past, nil)

	demoted := seedOrg(t, fixture.conn)
	insertTrial(t, fixture.conn, demoted, future, nil, &past)

	orgIDs := []string{converted, demoted}
	for _, orgID := range orgIDs {
		_, err := fixture.provisioner.ProvisionAPIKey(ctx, orgID, KeyTypeChat)
		require.NoError(t, err)
	}

	require.Equal(t, slices.Repeat([]float64{wantEnterpriseLimit}, len(orgIDs)), fixture.rowLimits(t, KeyTypeChat, orgIDs...),
		"a converted or demoted trial must not cap the key")
}

// TestGetCreditsUsed_ReportsKeyLimitOverTierDefault covers the organizations
// whose ceiling was moved by hand. Recomputing the amount from the account type
// would report the tier default and hide the raise the customer was given, so
// the reported ceiling has to come from the key.
func TestGetCreditsUsed_ReportsKeyLimitOverTierDefault(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	fixture := newTrialCapFixture(t)

	_, err := fixture.provisioner.ProvisionAPIKey(ctx, fixture.orgID, KeyTypeChat)
	require.NoError(t, err)

	const raised = wantEnterpriseLimit + 150
	limit := raised
	refreshed, err := fixture.provisioner.RefreshAPIKeyLimit(ctx, fixture.orgID, KeyTypeChat, &limit)
	require.NoError(t, err)
	require.Equal(t, raised, refreshed)

	_, reported, err := fixture.provisioner.GetCreditsUsed(ctx, fixture.orgID, KeyTypeChat)
	require.NoError(t, err)
	require.Equal(t, raised, reported, "the reported ceiling must follow the key, not the account type")
}

// TestGetCreditsUsed_ZeroKeyLimitReportsUncapped covers a row whose limit is
// zero, which means unlimited, not a request to invent the account-type
// default.
func TestGetCreditsUsed_ZeroKeyLimitReportsUncapped(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	fixture := newTrialCapFixture(t)

	_, err := repo.New(fixture.conn).CreateOpenRouterPolicyRow(ctx, repo.CreateOpenRouterPolicyRowParams{
		OrganizationID: fixture.orgID,
		KeyType:        string(KeyTypeChat),
		MonthlyCredits: 0,
	})
	require.NoError(t, err)

	_, reported, err := fixture.provisioner.GetCreditsUsed(ctx, fixture.orgID, KeyTypeChat)
	require.NoError(t, err)
	require.Zero(t, reported, "a row with no ceiling must report no cap")
}
