package main

import (
	"crypto/tls"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/tunnel/redisswitch"
	"github.com/speakeasy-api/gram/tunnel/redistls"
	"github.com/speakeasy-api/gram/tunnel/redistls/redistlstest"
)

// clearRouteStoreEnv unsets every variable buildRouteStore reads, so values
// from the shell cannot change the outcome. t.Setenv restores them.
func clearRouteStoreEnv(t *testing.T) {
	t.Helper()

	for _, name := range []string{"TUNNEL_REDIS_ADDR", "TUNNEL_REDIS_PASSWORD", "TUNNEL_REDIS_CA", redisswitch.EnvNextAddr, redisswitch.EnvNextPassword, redisswitch.EnvNextCA} {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
}

func TestRouteStoreIsPlaintextWithoutACA(t *testing.T) {
	clearRouteStoreEnv(t)
	server := miniredis.RunT(t)
	t.Setenv("TUNNEL_REDIS_ADDR", server.Addr())

	_, err := buildRouteStore(slog.New(slog.DiscardHandler))
	require.NoError(t, err)
}

func TestRouteStoreUsesTLSWithACA(t *testing.T) {
	clearRouteStoreEnv(t)
	ca := redistlstest.NewCA(t)
	server := ca.RunServer(t)
	t.Setenv("TUNNEL_REDIS_ADDR", server.Addr())
	t.Setenv("TUNNEL_REDIS_CA", ca.PEM)

	_, err := buildRouteStore(slog.New(slog.DiscardHandler))
	require.NoError(t, err)
}

func TestRouteStoreFailsStartupWhenTheCADoesNotMatch(t *testing.T) {
	clearRouteStoreEnv(t)
	server := redistlstest.NewCA(t).RunServer(t)
	t.Setenv("TUNNEL_REDIS_ADDR", server.Addr())
	t.Setenv("TUNNEL_REDIS_CA", redistlstest.NewCA(t).PEM)

	_, err := buildRouteStore(slog.New(slog.DiscardHandler))
	require.ErrorContains(t, err, "verify redis server certificate")
}

func TestTLSStartupCheckEndsWithinItsTimeout(t *testing.T) {
	t.Parallel()

	// A TLS server that completes the handshake and never answers a command.
	ca := redistlstest.NewCA(t)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", ca.ServerConfig(t, redistlstest.ServerOptions{IPAddresses: nil, DNSNames: nil, Expired: false}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { _ = conn.(*tls.Conn).Handshake() }()
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()

	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	const timeout = 200 * time.Millisecond
	started := time.Now()
	err = checkTLSRedis(&redis.Options{Addr: listener.Addr().String(), TLSConfig: config}, timeout)
	require.Error(t, err)
	require.Less(t, time.Since(started), 5*timeout, "the check must end with its own deadline")
}

func TestRouteStoreFailsStartupOnAnEmptyCA(t *testing.T) {
	clearRouteStoreEnv(t)
	t.Setenv("TUNNEL_REDIS_ADDR", "127.0.0.1:1")
	t.Setenv("TUNNEL_REDIS_CA", "")

	_, err := buildRouteStore(slog.New(slog.DiscardHandler))
	require.ErrorContains(t, err, "TUNNEL_REDIS_CA")
}
