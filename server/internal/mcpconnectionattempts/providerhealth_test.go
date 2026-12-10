package mcpconnectionattempts

import (
	"fmt"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestProviderCounts_Status(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		counts ProviderCounts
		want   ProviderStatus
	}{
		{"no attempts", ProviderCounts{}, ProviderQuiet},
		{"every threshold", ProviderCounts{Attempts: 10, Failures: 5, Organizations: 3, BaselineAttempts: 100, BaselineFailures: 1}, ProviderOutage},
		{"one organization", ProviderCounts{Attempts: 10, Failures: 5, Organizations: 1, BaselineAttempts: 100, BaselineFailures: 1}, ProviderElevated},
		{"too few failures", ProviderCounts{Attempts: 4, Failures: 4, Organizations: 3, BaselineAttempts: 100, BaselineFailures: 1}, ProviderElevated},
		{"rate near its baseline", ProviderCounts{Attempts: 10, Failures: 5, Organizations: 3, BaselineAttempts: 100, BaselineFailures: 40}, ProviderNormal},
		{"rate alone", ProviderCounts{Attempts: 2, Failures: 2, Organizations: 2, BaselineAttempts: 100, BaselineFailures: 1}, ProviderTooFewAttempts},
		{"no baseline", ProviderCounts{Attempts: 10, Failures: 5, Organizations: 3, BaselineAttempts: 0, BaselineFailures: 0}, ProviderOutage},
		{"one threshold", ProviderCounts{Attempts: 100, Failures: 5, Organizations: 1, BaselineAttempts: 100, BaselineFailures: 5}, ProviderNormal},
		{"healthy", ProviderCounts{Attempts: 50, Failures: 0, Organizations: 0, BaselineAttempts: 300, BaselineFailures: 1}, ProviderNormal},
		{"sign-in abandons above baseline", ProviderCounts{Attempts: 10, SignInAbandons: 6, SignInAbandonOrganizations: 3, BaselineAttempts: 100, BaselineSignInAbandons: 2}, ProviderElevated},
		{"too few sign-in abandons", ProviderCounts{Attempts: 4, SignInAbandons: 4, SignInAbandonOrganizations: 3, BaselineAttempts: 100, BaselineSignInAbandons: 0}, ProviderTooFewAttempts},
		{"one attempt", ProviderCounts{Attempts: 1, BaselineAttempts: 100}, ProviderTooFewAttempts},
		{"just enough attempts", ProviderCounts{Attempts: ProviderMinAttempts, BaselineAttempts: 100}, ProviderNormal},
		{"too few attempts can still be elevated", ProviderCounts{Attempts: 3, Failures: 3, Organizations: 3, BaselineAttempts: 100, BaselineFailures: 0}, ProviderElevated},
		{"sign-in abandons in two organizations", ProviderCounts{Attempts: 10, SignInAbandons: 8, SignInAbandonOrganizations: 2, BaselineAttempts: 100, BaselineSignInAbandons: 0}, ProviderNormal},
		{"sign-in abandons near their baseline", ProviderCounts{Attempts: 10, SignInAbandons: 5, SignInAbandonOrganizations: 3, BaselineAttempts: 100, BaselineSignInAbandons: 40}, ProviderNormal},
		{"sign-in abandons alone never make an outage", ProviderCounts{Attempts: 100, SignInAbandons: 100, SignInAbandonOrganizations: 20, BaselineAttempts: 100, BaselineSignInAbandons: 0}, ProviderElevated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, tc.counts.Status())
		})
	}
}

func TestValidProviderLabel(t *testing.T) {
	t.Parallel()

	require.True(t, ValidProviderLabel("accounts.google.com"))
	require.True(t, ValidProviderLabel(LabelOther))
	require.False(t, ValidProviderLabel("acme.okta.com"), "a tenant host is never a label")
	require.False(t, ValidProviderLabel(""))
}

// providerStaffOrg is the staff organization providerFixture's reads configure.
const providerStaffOrg = "org-staff"

// providerFixture writes attempts for one provider. The ClickHouse database is
// shared by every test in the package, so each test uses its own provider.
type providerFixture struct {
	t        *testing.T
	conn     driver.Conn
	provider string
	now      time.Time
}

func newProviderFixture(t *testing.T, provider string) *providerFixture {
	t.Helper()
	return &providerFixture{t: t, conn: clickhouseConn(t), provider: provider, now: time.Now().UTC()}
}

func (f *providerFixture) attempt(org string, startedAgo time.Duration) Attempt {
	return AttemptAt(uuid.New(), f.now.Add(-startedAgo), ServerScope(org, uuid.New(), uuid.New(), AppDCR))
}

// write records rows in order, one second apart.
func (f *providerFixture) write(attempt Attempt, steps ...func(Attempt, time.Time) (Row, error)) {
	f.t.Helper()
	rows := make([]Row, 0, len(steps))
	for i, step := range steps {
		row, err := step(attempt, attempt.StartedAt().Add(time.Duration(i)*time.Second))
		require.NoError(f.t, err)
		rows = append(rows, row)
	}
	require.NoError(f.t, AppendRows(f.t.Context(), f.conn, rows))
}

func (f *providerFixture) step(step Step, what Happened, final bool) func(Attempt, time.Time) (Row, error) {
	return func(a Attempt, at time.Time) (Row, error) {
		return RowAt(a, step, what, final, at, Provider("https://"+f.provider+"/oauth"))
	}
}

// writeDay adds attempts to the daily table, daysAgo whole days before today, and returns that day.
func (f *providerFixture) writeDay(daysAgo int, outcome, reason, fixed string, attempts uint64) time.Time {
	f.t.Helper()
	day := f.now.Truncate(24*time.Hour).AddDate(0, 0, -daysAgo)
	batch, err := f.conn.PrepareBatch(f.t.Context(), `INSERT INTO `+OutcomesDailyTable+` (day, provider, app, client_family, step, outcome, reason, fixed_by, attempts)`)
	require.NoError(f.t, err)
	require.NoError(f.t, batch.Append(day, f.provider, AppDCR.key, "", StepProviderRefresh.String(), outcome, reason, fixed, attempts))
	require.NoError(f.t, batch.Send())
	return day
}

func (f *providerFixture) read(window time.Duration, trendDays int) ProviderHealthReport {
	f.t.Helper()
	health := NewProviderHealth(testenv.NewLogger(f.t), f.conn, staff.NewOrganization(providerStaffOrg))
	health.now = func() time.Time { return f.now }
	reports, err := health.Read(f.t.Context(), ProviderHealthQuery{Provider: f.provider, Window: window, TrendDays: trendDays})
	require.NoError(f.t, err)
	require.Len(f.t, reports, 1)
	return reports[0]
}

func TestProviderHealth_OutageAcrossOrganizationsNamesNone(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.squareup.com")
	f.writeDay(3, string(OutcomeConnected), "", "", 20)
	orgs := []string{"org-" + uuid.NewString(), "org-" + uuid.NewString(), "org-" + uuid.NewString()}
	for i := range 6 {
		f.write(f.attempt(orgs[i%len(orgs)], 10*time.Minute), f.step(StepProviderRefresh, CodeProviderUnavailable, true))
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, ProviderOutage, report.Status)
	require.Equal(t, ProviderCounts{Attempts: 6, Failures: 6, Organizations: 3, BaselineAttempts: 20, BaselineFailures: 0}, report.Counts)
	require.Equal(t, []ProviderFailure{{Step: StepProviderRefresh.String(), Reason: CodeProviderUnavailable.String(), Attempts: 6}}, report.Failures)

	printed := fmt.Sprintf("%+v", report)
	for _, org := range orgs {
		require.NotContains(t, printed, org)
	}
}

func TestProviderHealth_OneOrganizationIsNotAnOutage(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.paypal.com")
	org := "org-" + uuid.NewString()
	for range 6 {
		f.write(f.attempt(org, 10*time.Minute), f.step(StepProviderRefresh, CodeProviderServerError, true))
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, ProviderElevated, report.Status)
	require.Equal(t, 1, report.Counts.Organizations)
}

func TestProviderHealth_CountsReconnectLoopsAndAbandons(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.canva.com")
	org := "org-" + uuid.NewString()
	f.write(f.attempt(org, 3*time.Hour),
		f.step(StepProviderSignIn, ResultSignedIn, false),
		f.step(StepDiscoveryMember, CodeRejectedByMember, false))
	f.write(f.attempt(org, 3*time.Hour), f.step(StepProviderSignIn, ResultAccepted, false))
	f.write(f.attempt(org, 10*time.Minute), f.step(StepProviderSignIn, ResultAccepted, false))
	f.write(f.attempt(org, 3*time.Hour),
		f.step(StepDiscoveryMember, CodeNeedsSignIn, false),
		f.step(StepProviderSignIn, ResultSignedIn, true))

	report := f.read(24*time.Hour, 0)
	require.Equal(t, uint64(1), report.ReconnectLoops, "a first connect that signs in after needing to is not a loop")
	require.Equal(t, []ProviderStepCount{{Step: StepProviderSignIn.String(), Attempts: 1}}, report.Abandoned, "an attempt still in its live window is not abandoned")
	require.Equal(t, []ProviderFailure{{Step: StepDiscoveryMember.String(), Reason: CodeRejectedByMember.String(), Attempts: 1}}, report.Failures)
	require.Equal(t, ProviderQuiet, report.Status, "nothing ended in the last hour")
}

func TestProviderHealth_DailyTrendFromTheLongTermTable(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.box.com")
	day := f.writeDay(2, string(OutcomeConnected), "", "", 10)
	f.writeDay(2, string(OutcomeFailed), CodeProviderUnavailable.String(), string(FixedByRetry), 2)
	f.writeDay(2, string(OutcomeFailed), CodeProviderUnavailable.String(), "", 1)
	f.writeDay(2, string(OutcomeAbandoned), "", "", 3)

	report := f.read(time.Hour, 7)
	require.Equal(t, ProviderQuiet, report.Status)
	require.Equal(t, uint64(16), report.Counts.BaselineAttempts, "the baseline comes from the same table")
	require.Equal(t, uint64(3), report.Counts.BaselineFailures)
	require.Len(t, report.Daily, 1)
	require.True(t, day.Equal(report.Daily[0].Day))
	require.Equal(t, ProviderDay{Day: report.Daily[0].Day, Provider: f.provider, Attempts: 16, Failed: 3, Abandoned: 3, Fixed: 2}, report.Daily[0])
}

func TestProviderHealth_RefusesUnboundedReads(t *testing.T) {
	t.Parallel()

	health := NewProviderHealth(testenv.NewLogger(t), nil, staff.Organization{})
	_, err := health.Read(t.Context(), ProviderHealthQuery{Provider: "", Window: OutageBaseline + time.Hour, TrendDays: 0})
	require.Error(t, err)
	_, err = health.Read(t.Context(), ProviderHealthQuery{Provider: "", Window: time.Hour, TrendDays: ProviderHealthMaxTrendDays + 1})
	require.Error(t, err)
}

func TestProviderHealth_LiveAttemptIsNotCounted(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.figma.com")
	for range 6 {
		f.write(f.attempt("org-"+uuid.NewString(), 10*time.Minute), f.step(StepProviderRefresh, CodeProviderUnavailable, false))
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, ProviderQuiet, report.Status, "a provider fault still being retried is not a failure yet")
	require.Zero(t, report.Counts.Failures)
}

func TestProviderHealth_LeavesOutTheDemoOrganization(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.zapier.com")
	for range 6 {
		f.write(f.attempt(constants.DemoOrganizationID, 10*time.Minute), f.step(StepProviderRefresh, CodeProviderUnavailable, true))
	}

	health := NewProviderHealth(testenv.NewLogger(t), f.conn, staff.Organization{})
	reports, err := health.Read(t.Context(), ProviderHealthQuery{Provider: f.provider, Window: time.Hour, TrendDays: 0})
	require.NoError(t, err)
	require.Len(t, reports, 1)
	require.Equal(t, ProviderQuiet, reports[0].Status)
	require.Equal(t, noProviderCounts, reports[0].Counts)
}

func TestProviderHealth_ReportsEveryKnownProvider(t *testing.T) {
	t.Parallel()

	health := NewProviderHealth(testenv.NewLogger(t), clickhouseConn(t), staff.Organization{})
	reports, err := health.Read(t.Context(), ProviderHealthQuery{Provider: "", Window: time.Hour, TrendDays: 0})
	require.NoError(t, err)

	byProvider := map[string]ProviderHealthReport{}
	for _, report := range reports {
		byProvider[report.Provider] = report
	}
	for host := range knownProviderHosts {
		require.Contains(t, byProvider, host)
	}
	require.Equal(t, ProviderQuiet, byProvider["connect.stripe.com"].Status, "a provider with no rows is quiet, not missing")
	for i := 1; i < len(reports); i++ {
		require.GreaterOrEqual(t, reports[i-1].Counts.Attempts, reports[i].Counts.Attempts, "busiest in the last hour first")
	}
}

func TestProviderHealth_StoppedAttemptCountsOnceItsLiveWindowEnds(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.monday.com")
	orgs := []string{"org-" + uuid.NewString(), "org-" + uuid.NewString(), "org-" + uuid.NewString()}
	for i := range 6 {
		f.write(f.attempt(orgs[i%len(orgs)], 30*time.Minute), f.step(StepProviderRefresh, CodeProviderUnavailable, false))
	}

	before := f.read(time.Hour, 0)
	require.Equal(t, ProviderQuiet, before.Status, "still live, so still recoverable")

	f.now = f.now.Add(45 * time.Minute)
	after := f.read(time.Hour, 0)
	require.Equal(t, ProviderOutage, after.Status)
	require.Equal(t, ProviderCounts{Attempts: 6, Failures: 6, Organizations: 3, BaselineAttempts: 0, BaselineFailures: 0}, after.Counts, "counted once, when its live window ended")
}

func TestProviderHealth_AttemptEndingInTheWindowCounts(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "auth.monday.com")
	attempt := f.attempt("org-"+uuid.NewString(), 90*time.Minute)
	f.write(attempt, f.step(StepProviderSignIn, ResultSignedIn, false), func(a Attempt, _ time.Time) (Row, error) {
		return RowAt(a, StepProviderToken, CodeProviderUnavailable, true, a.StartedAt().Add(80*time.Minute), Provider("https://"+f.provider+"/oauth"))
	})

	report := f.read(time.Hour, 0)
	require.Equal(t, uint64(1), report.Counts.Attempts, "it started before the window but ended inside it")
	require.Equal(t, uint64(1), report.Counts.Failures)
}

func TestProviderHealth_CountsTheProviderThatEndedTheAttempt(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.notion.com")
	other := "mcp.asana.com"
	for range 5 {
		attempt := f.attempt("org-"+uuid.NewString(), 10*time.Minute)
		f.write(attempt,
			func(a Attempt, at time.Time) (Row, error) {
				return RowAt(a, StepProviderSignIn, ResultSignedIn, false, at, Provider("https://"+other+"/oauth"))
			},
			f.step(StepProviderRefresh, CodeProviderUnavailable, true))
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, uint64(5), report.Counts.Failures, "the gateway's second member failed")
	require.Equal(t, []ProviderFailure{{Step: StepProviderRefresh.String(), Reason: CodeProviderUnavailable.String(), Attempts: 5}}, report.Failures)

	asana := newProviderFixture(t, other).read(time.Hour, 0)
	require.Zero(t, asana.Counts.Attempts, "the first member's provider is not blamed")
}

func TestProviderHealth_BlockedStopIsNotAFailure(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.sentry.dev")
	f.write(f.attempt("org-"+uuid.NewString(), 3*time.Hour), f.step(StepDiscoveryMember, CodeNeedsSignIn, false))

	report := f.read(24*time.Hour, 0)
	require.Empty(t, report.Failures, "a stop on a blocking reason is blocked, as End says")
	require.Empty(t, report.Abandoned)
}

// Address rows keep the configured host, and still never count as the provider's failures.
func TestProviderHealth_AddressRowsWithAHostAreNotCounted(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "account.box.com")
	orgs := []string{"org-" + uuid.NewString(), "org-" + uuid.NewString(), "org-" + uuid.NewString()}
	for i := range ProviderMinAttempts {
		code := CodeAddressNotAllowed
		if i%2 == 1 {
			code = CodeAddressNotFound
		}
		attempt := f.attempt(orgs[i%len(orgs)], 10*time.Minute)
		f.write(attempt, f.step(StepProviderRefresh, code, true))
		row, err := RowAt(attempt, StepProviderRefresh, code, true, attempt.StartedAt(), Provider("https://account.box.com/oauth"))
		require.NoError(t, err)
		require.Equal(t, "account.box.com", row.ProviderHost)
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, ProviderNormal, report.Status)
	require.Equal(t, uint64(ProviderMinAttempts), report.Counts.Attempts, "the host is kept, so the attempts are the provider's")
	require.Zero(t, report.Counts.Failures)
	require.Zero(t, report.Counts.Organizations)
}

func TestProviderHealth_RelabelsStoredDailyProviders(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, LabelOther)
	stray := "acme-" + uuid.NewString()[:8] + ".okta.com"
	stored := f.provider
	f.provider = stray
	day := f.writeDay(2, string(OutcomeConnected), "", "", 4)
	f.provider = stored

	report := f.read(time.Hour, 7)
	require.Equal(t, LabelOther, report.Provider)
	found := false
	for _, d := range report.Daily {
		require.Equal(t, LabelOther, d.Provider, "a stored tenant host is shown as other")
		found = found || d.Day.Equal(day)
	}
	require.True(t, found)
	require.NotContains(t, fmt.Sprintf("%+v", report), stray)
}

func TestProviderHealth_ManySignInAbandonsAreElevatedNotAnOutage(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.vercel.com")
	f.writeDay(2, string(OutcomeConnected), "", "", 100)
	orgs := []string{"org-" + uuid.NewString(), "org-" + uuid.NewString(), "org-" + uuid.NewString()}
	for i := range 6 {
		f.write(f.attempt(orgs[i%len(orgs)], 70*time.Minute), f.step(StepProviderSignIn, ResultAccepted, false))
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, ProviderElevated, report.Status)
	require.Equal(t, uint64(6), report.Counts.SignInAbandons)
	require.Equal(t, 3, report.Counts.SignInAbandonOrganizations)
	require.Zero(t, report.Counts.Failures)
	require.True(t, report.Counts.SignInAbandonsElevated())
	require.False(t, report.Counts.FailuresElevated())
}

func TestProviderHealth_FewSignInAbandonsStayNormal(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "vercel.com")
	org := "org-" + uuid.NewString()
	for range ProviderMinAttempts {
		f.write(f.attempt(org, 70*time.Minute), f.step(StepProviderSignIn, ResultAccepted, false))
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, ProviderNormal, report.Status, "one organization's closed tabs cannot trip it")
}

// A gateway listing's failure leaves provider health as it was; the call failing in the same outage counts once.
func TestProviderHealth_ListingFailuresAreNotCounted(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.cloudflare.com")
	org, member := "org-"+uuid.NewString(), uuid.New()
	failed := func(step Step, final bool) func(Attempt, time.Time) (Row, error) {
		return func(a Attempt, at time.Time) (Row, error) {
			return RowAt(a, step, CodeProviderServerError, final, at, Provider("https://"+f.provider+"/mcp"), Member(member))
		}
	}
	gateway := func() Attempt {
		return AttemptAt(uuid.New(), f.now.Add(-10*time.Minute), GatewayScope(org, uuid.New(), uuid.New(), AppDCR))
	}
	f.write(gateway(), failed(StepDiscoveryMember, true))
	listingOnly := f.read(time.Hour, 0)
	require.Zero(t, listingOnly.Counts.Attempts, "a listing alone names no provider")
	require.Empty(t, listingOnly.Failures)

	f.write(gateway(), failed(StepMCPRequest, true))
	// A sign-in attempt that stopped on a failed listing is the sign-in provider's attempt, not its failure.
	f.write(f.attempt(org, 90*time.Minute), f.step(StepProviderSignIn, ResultSignedIn, false), failed(StepDiscoveryMember, false))
	report := f.read(time.Hour, 0)
	require.Equal(t, uint64(2), report.Counts.Attempts, "the call and the sign-in, not the listing")
	require.Equal(t, uint64(1), report.Counts.Failures, "the call alone")
	require.ElementsMatch(t, []ProviderFailure{
		{Step: StepMCPRequest.String(), Reason: CodeProviderServerError.String(), Attempts: 1},
		{Step: StepDiscoveryMember.String(), Reason: CodeProviderServerError.String(), Attempts: 1},
	}, report.Failures, "how attempts ended, which the sign-in's listing did as before")
}

func TestProviderHealth_StaffOrganizationIsNotCountedAsAnOrganization(t *testing.T) {
	t.Parallel()

	f := newProviderFixture(t, "mcp.supabase.com")
	f.writeDay(2, string(OutcomeConnected), "", "", 100)
	for _, org := range []string{"org-" + uuid.NewString(), "org-" + uuid.NewString(), providerStaffOrg} {
		for range 2 {
			f.write(f.attempt(org, 10*time.Minute), f.step(StepProviderRefresh, CodeProviderUnavailable, true))
			f.write(f.attempt(org, 70*time.Minute), f.step(StepProviderSignIn, ResultAccepted, false))
		}
	}

	report := f.read(time.Hour, 0)
	require.Equal(t, uint64(6), report.Counts.Failures, "its attempts still count")
	require.Equal(t, 2, report.Counts.Organizations, "as in the daily table's three-organization rule")
	require.Equal(t, uint64(6), report.Counts.SignInAbandons)
	require.Equal(t, 2, report.Counts.SignInAbandonOrganizations)
	require.Equal(t, ProviderElevated, report.Status, "two customers and staff are not an outage")
}
