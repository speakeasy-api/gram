package problemalerts

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
)

func TestTimes_WritesDatesOnlyWhereTheyChange(t *testing.T) {
	t.Parallel()
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		require.NoError(t, err)
		return v
	}
	problem := func(since, last string, start mcpconnectionattempts.Start) problems.Problem {
		return problems.Problem{Since: at(since), LastFailedAt: at(last), SinceStart: start}
	}
	otherApp := problem("2026-12-15T09:00:00Z", "2026-12-15T17:42:00Z", mcpconnectionattempts.StartFirstFailure)
	otherApp.OtherAppsWorked = true

	cases := []struct {
		name         string
		p            problems.Problem
		success, now time.Time
		want         string
	}{
		{
			name: "answered after the last failure", p: problem("2026-12-14T19:59:30Z", "2026-12-15T17:42:00Z", mcpconnectionattempts.StartFirstFailure), success: at("2026-12-15T18:04:00Z"), now: at("2026-12-15T18:30:00Z"),
			want: "Since Dec 14 19:59 UTC (22h) · last failure Dec 15 17:42 · server last answered anyone 18:04",
		},
		{
			name: "another app worked is not a recorded answer", p: otherApp, success: time.Time{}, now: at("2026-12-15T18:00:00Z"),
			want: "Since Dec 15 09:00 UTC (9h) · last failure 17:42",
		},
		{
			name: "last answered before it started", p: problem("2026-12-15T10:00:00Z", "2026-12-15T12:00:00Z", mcpconnectionattempts.StartFirstFailure), success: at("2026-12-14T09:00:00Z"), now: at("2026-12-15T10:45:00Z"),
			want: "Since Dec 15 10:00 UTC (45m) · last failure 12:00 · server last answered anyone Dec 14 09:00",
		},
		{
			name: "never answered", p: problem("2026-12-15T09:00:00Z", "2026-12-15T17:42:00Z", mcpconnectionattempts.StartFirstFailure), success: time.Time{}, now: at("2026-12-15T18:00:00Z"),
			want: "Since Dec 15 09:00 UTC (9h) · last failure 17:42",
		},
		{
			name: "start not read", p: problem("2026-12-12T19:59:00Z", "2026-12-15T17:42:00Z", mcpconnectionattempts.StartEarliestSeen), success: time.Time{}, now: at("2026-12-15T18:00:00Z"),
			want: "Since Dec 12 19:59 UTC or earlier (2d+) · last failure Dec 15 17:42",
		},
		{
			name: "across a year", p: problem("2026-12-31T23:00:00Z", "2027-01-01T01:00:00Z", mcpconnectionattempts.StartFirstFailure), success: at("2026-12-20T08:00:00Z"), now: at("2027-01-01T02:00:00Z"),
			want: "Since Dec 31 2026 23:00 UTC (3h) · last failure Jan 1 2027 01:00 · server last answered anyone Dec 20 2026 08:00",
		},
		{
			name: "an answer in the next year carries the year", p: problem("2026-12-31T20:00:00Z", "2026-12-31T22:00:00Z", mcpconnectionattempts.StartFirstFailure), success: at("2027-01-01T00:30:00Z"), now: at("2027-01-01T00:40:00Z"),
			want: "Since Dec 31 2026 20:00 UTC (4h) · last failure 22:00 · server last answered anyone Jan 1 2027 00:30",
		},
		{
			name: "not UTC", p: problem("2026-12-14T19:59:00-08:00", "2026-12-15T17:42:00-08:00", mcpconnectionattempts.StartFirstFailure), success: time.Time{}, now: at("2026-12-16T02:00:00Z"),
			want: "Since Dec 15 03:59 UTC (22h) · last failure Dec 16 01:42",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, times(tc.p, tc.success, tc.now))
		})
	}
}

func TestDuration_IsCompact(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{{-time.Minute, "0m"}, {45 * time.Minute, "45m"}, {time.Hour, "1h"}, {47 * time.Hour, "47h"}, {48 * time.Hour, "2d"}, {80 * time.Hour, "3d"}} {
		require.Equal(t, tc.want, duration(tc.d), tc.d)
	}
}

// A slug shows as written in Slack: underscores stay, and a backtick cannot end the mark.
func TestLiteral_MarksSlugsAsCode(t *testing.T) {
	t.Parallel()
	require.Equal(t, "`_wiki_`", literal("_wiki_"))
	require.Equal(t, "`ab`", literal("a`b"))
	require.Empty(t, literal("`"))
}

// Printed raw, a value must not mention a channel, link or break its line.
func TestPrintable_EscapesSlackMarkup(t *testing.T) {
	t.Parallel()
	require.Equal(t, "3 people can't sign in to &lt;!channel&gt; &amp; &lt;https://x|y&gt; now", printable("3 people can't sign in to <!channel> & <https://x|y>\nnow"))
}
