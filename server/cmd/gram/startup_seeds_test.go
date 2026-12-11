package gram

import (
	"flag"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
)

func TestSelectStartupSeeds(t *testing.T) {
	t.Parallel()

	seeds := []activities.StartupSeed{
		{Name: "first", Version: "v1", Apply: nil, Timeout: 0},
		{Name: "second", Version: "v1", Apply: nil, Timeout: 0},
	}

	all, err := selectStartupSeeds(seeds, nil)
	require.NoError(t, err)
	require.Equal(t, seeds, all)

	one, err := selectStartupSeeds(seeds, []string{"second"})
	require.NoError(t, err)
	require.Equal(t, seeds[1:], one)

	reversed, err := selectStartupSeeds(seeds, []string{"second", "first"})
	require.NoError(t, err)
	require.Equal(t, []activities.StartupSeed{seeds[1], seeds[0]}, reversed)

	_, err = selectStartupSeeds(seeds, []string{"missing"})
	require.ErrorContains(t, err, `unknown startup seed "missing"; known seeds: first, second`)
}

func TestParseAppSeedOutboundOrigin(t *testing.T) {
	t.Parallel()

	none, err := parseAppSeedOutboundOrigin("")
	require.NoError(t, err)
	require.Nil(t, none)

	origin, err := parseAppSeedOutboundOrigin("https://app.example.test/")
	require.NoError(t, err)
	require.Equal(t, "https://app.example.test", origin.String())

	for _, raw := range []string{"app.example.test", "ftp://app.example.test", "https://app.example.test/callback"} {
		_, err := parseAppSeedOutboundOrigin(raw)
		require.Error(t, err, raw)
	}
}

func TestAppSeedReadsOutboundCallbackURLFromServerEnv(t *testing.T) {
	t.Setenv("GRAM_OUTBOUND_CALLBACK_URL", "https://app.example.test")

	for _, newCommand := range []func() *cli.Command{newAppSeedCommand, newStartCommand, newWorkerCommand} {
		command := newCommand()
		set := flag.NewFlagSet(command.Name, flag.ContinueOnError)
		require.NoError(t, requireFlag(t, command.Flags, outboundCallbackURLFlag).Apply(set))
		require.NoError(t, set.Parse(nil))
		require.Equal(t, "https://app.example.test", cli.NewContext(nil, set, nil).String(outboundCallbackURLFlag), command.Name)
	}
}

func TestCatalogueGeneration(t *testing.T) {
	t.Parallel()

	stamped, ok := catalogueGeneration("2026-12-10T23:13:50+10:00")
	require.True(t, ok)
	require.True(t, stamped.Equal(time.Date(2026, 12, 10, 13, 13, 50, 0, time.UTC)))

	for _, raw := range []string{"", "not-a-time"} {
		unstamped, ok := catalogueGeneration(raw)
		require.False(t, ok, raw)
		require.True(t, unstamped.IsZero(), "an unstamped build gets the lowest generation")
		require.True(t, unstamped.Before(stamped))
	}
}

func TestCatalogueSeedVersionDiffersPerBuild(t *testing.T) {
	t.Parallel()

	a := time.Date(2026, 12, 10, 13, 13, 50, 0, time.UTC)
	b := a.Add(time.Hour)
	require.NotEqual(t, catalogueSeedVersion("v1", a), catalogueSeedVersion("v1", b),
		"a build that restores older catalogue content still gets its own seed run")
	require.Equal(t, "v1-20261210T131350Z", catalogueSeedVersion("v1", a),
		"replicas of one build share a seed run")
}

func TestStartupSeedsHaveDistinctNames(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}
	for _, seed := range startupSeeds(nil, nil, nil, nil, nil) {
		require.NotEmpty(t, seed.Name)
		require.NotEmpty(t, seed.Version)
		require.False(t, seen[seed.Name], "seed names key workflow IDs, so they must be distinct: %s", seed.Name)
		seen[seed.Name] = true
	}
}
