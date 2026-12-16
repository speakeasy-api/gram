package gram

import (
	"os"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v2"

	"github.com/speakeasy-api/gram/tunnel/redisswitch"
	"github.com/speakeasy-api/gram/tunnel/redistls"
	"github.com/speakeasy-api/gram/tunnel/redistls/redistlstest"
)

// unsetEnv removes name for the rest of the test, so a value from the shell
// or mise.toml cannot change the outcome. t.Setenv restores the original.
func unsetEnv(t *testing.T, name string) {
	t.Helper()

	t.Setenv(name, "")
	require.NoError(t, os.Unsetenv(name))
}

// runRedisCAApp runs a command with the redis flags and returns what
// redisCacheCA read.
func runRedisCAApp(t *testing.T, args ...string) *string {
	t.Helper()

	var got *string
	app := &cli.App{
		Name: "gram",
		Commands: []*cli.Command{{
			Name:  "probe",
			Flags: redisFlags(),
			Action: func(c *cli.Context) error {
				got = redisCacheCA(c)
				return nil
			},
		}},
	}
	require.NoError(t, app.RunContext(t.Context(), append([]string{"gram", "probe"}, args...)))

	return got
}

func TestEveryCommandWithARedisAddressTakesItsCA(t *testing.T) {
	t.Parallel()

	var walk func(prefix string, commands []*cli.Command)
	checked := 0
	walk = func(prefix string, commands []*cli.Command) {
		for _, command := range commands {
			name := prefix + command.Name
			names := map[string]bool{}
			for _, flag := range command.Flags {
				for _, flagName := range flag.Names() {
					names[flagName] = true
				}
			}
			if names["redis-cache-addr"] {
				checked++
				require.True(t, names["redis-cache-ca"], "command %q reads the redis address but not its CA, so a configured CA would be ignored", name)
			}
			walk(name+" ", command.Subcommands)
		}
	}
	walk("", newApp().Commands)

	require.Positive(t, checked)
}

//nolint:paralleltest // unsetEnv changes the process environment.
func TestRedisCacheCAIsUnsetByDefault(t *testing.T) {
	unsetEnv(t, "GRAM_REDIS_CACHE_CA")

	require.Nil(t, runRedisCAApp(t))
}

func TestRedisCacheCASetButEmptyCountsAsConfigured(t *testing.T) {
	t.Setenv("GRAM_REDIS_CACHE_CA", "")

	got := runRedisCAApp(t)
	require.NotNil(t, got, "an empty CA must fail startup, not mean plaintext")
	require.Empty(t, *got)
}

func TestRedisCacheCAReadsTheEnvironment(t *testing.T) {
	ca := redistlstest.NewCA(t)
	t.Setenv("GRAM_REDIS_CACHE_CA", ca.PEM)

	got := runRedisCAApp(t)
	require.NotNil(t, got)
	require.Equal(t, ca.PEM, *got)
}

//nolint:paralleltest // unsetEnv changes the process environment.
func TestNewRedisClientWithoutACAIsPlaintext(t *testing.T) {
	unsetEnv(t, redisswitch.EnvNextAddr)
	unsetEnv(t, redisswitch.EnvNextCA)
	server := miniredis.RunT(t)

	client, err := newRedisClient(t.Context(), redisClientOptions{redisAddr: server.Addr(), redisPassword: "", redisCA: nil, enableTracing: false})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.Nil(t, client.Options().TLSConfig)
	require.NoError(t, client.Set(t.Context(), "k", "v", 0).Err())
	require.True(t, server.Exists("k"))
}

//nolint:paralleltest // unsetEnv changes the process environment.
func TestNewRedisClientUsesTLSWithACA(t *testing.T) {
	unsetEnv(t, redisswitch.EnvNextAddr)
	unsetEnv(t, redisswitch.EnvNextCA)
	ca := redistlstest.NewCA(t)
	server := ca.RunServer(t)

	client, err := newRedisClient(t.Context(), redisClientOptions{redisAddr: server.Addr(), redisPassword: "", redisCA: new(ca.PEM), enableTracing: false})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.NoError(t, client.Set(t.Context(), "k", "v", 0).Err())
	require.True(t, server.Exists("k"))
}

//nolint:paralleltest // unsetEnv changes the process environment.
func TestNewRedisClientRefusesAServerSignedByAnotherCA(t *testing.T) {
	unsetEnv(t, redisswitch.EnvNextAddr)
	unsetEnv(t, redisswitch.EnvNextCA)
	server := redistlstest.NewCA(t).RunServer(t)
	other := redistlstest.NewCA(t)

	_, err := newRedisClient(t.Context(), redisClientOptions{redisAddr: server.Addr(), redisPassword: "", redisCA: new(other.PEM), enableTracing: false})
	require.ErrorContains(t, err, "verify redis server certificate")
}

func TestNewRedisClientRefusesABadCA(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		ca   string
	}{
		{name: "empty", ca: ""},
		{name: "not pem", ca: "not a certificate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// The address is never dialled: the CA is checked first.
			_, err := newRedisClient(t.Context(), redisClientOptions{redisAddr: "127.0.0.1:1", redisPassword: "", redisCA: new(tc.ca), enableTracing: false})
			require.ErrorIs(t, err, redistls.ErrNoCertificate)
			require.ErrorContains(t, err, "redis cache CA")
		})
	}
}

func TestNewRedisClientRefusesABadNextCA(t *testing.T) {
	t.Setenv(redisswitch.EnvNextAddr, "127.0.0.1:1")
	t.Setenv(redisswitch.EnvNextCA, "")

	_, err := newRedisClient(t.Context(), redisClientOptions{redisAddr: "127.0.0.1:1", redisPassword: "", redisCA: nil, enableTracing: false})
	require.ErrorIs(t, err, redistls.ErrNoCertificate)
	require.ErrorContains(t, err, redisswitch.EnvNextCA)
}
