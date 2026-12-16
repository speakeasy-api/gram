package redisswitch

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/tunnel/redistls"
	"github.com/speakeasy-api/gram/tunnel/redistls/redistlstest"
)

// instance is one Redis server and how a client reaches it.
type instance struct {
	server *miniredis.Miniredis
	target Target
}

// plaintextInstance starts a plaintext server that requires password.
func plaintextInstance(t *testing.T, password string) instance {
	t.Helper()

	server := miniredis.RunT(t)
	server.RequireAuth(password)
	return instance{server: server, target: Target{Addr: server.Addr(), Password: password, TLS: nil}}
}

// tlsInstance starts a TLS-only server that requires password, with a
// certificate signed by its own CA, and returns a target that trusts that CA.
func tlsInstance(t *testing.T, password string) instance {
	t.Helper()

	ca := redistlstest.NewCA(t)
	server := ca.RunServer(t)
	server.RequireAuth(password)

	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)
	return instance{server: server, target: Target{Addr: server.Addr(), Password: password, TLS: config}}
}

type tlsFixture struct {
	current instance
	next    instance
	sw      *Switch
	client  *redis.Client
}

// newTLSFixture arms current and returns a client that follows its switch to
// next. The two instances take different passwords, so a command that reached
// an instance with the other one's password would fail.
func newTLSFixture(t *testing.T, current, next instance) *tlsFixture {
	t.Helper()

	require.NoError(t, current.server.Set(stateKey, valueCurrent))

	opts := &redis.Options{
		Addr:        current.target.Addr,
		Password:    current.target.Password,
		TLSConfig:   current.target.TLS,
		DialTimeout: time.Second,
	}
	sw, err := start(t.Context(), slog.New(slog.DiscardHandler), DefaultRole, current.target, next.target, opts.DialTimeout)
	require.NoError(t, err)

	client := sw.client(opts)
	t.Cleanup(func() { _ = client.Close() })

	return &tlsFixture{current: current, next: next, sw: sw, client: client}
}

func (f *tlsFixture) move(t *testing.T) {
	t.Helper()

	require.NoError(t, f.current.server.Set(stateKey, movedPrefix+"run-1"))
	require.Eventually(t, func() bool {
		got, _ := f.sw.load()
		return got == stateNext
	}, settle, 10*time.Millisecond)
}

func TestSwitchMovesFromPlaintextToTLS(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, plaintextInstance(t, currentPassword), tlsInstance(t, nextPassword))
	require.NoError(t, f.client.Set(t.Context(), "before", "v", 0).Err())
	require.True(t, f.current.server.Exists("before"))

	f.move(t)

	require.NoError(t, f.client.Set(t.Context(), "after", "v", 0).Err())
	require.True(t, f.next.server.Exists("after"))
	require.False(t, f.current.server.Exists("after"))
}

func TestSwitchMovesFromTLSToPlaintext(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, tlsInstance(t, currentPassword), plaintextInstance(t, nextPassword))
	require.NoError(t, f.client.Set(t.Context(), "before", "v", 0).Err())
	require.True(t, f.current.server.Exists("before"))

	// The pool holds a TLS connection to the current instance, which the move
	// closes. The first command afterwards must not fail on it.
	f.move(t)

	require.NoError(t, f.client.Set(t.Context(), "after", "v", 0).Err())
	require.True(t, f.next.server.Exists("after"))
	require.False(t, f.current.server.Exists("after"))
}

func TestSwitchMovesBetweenTwoTLSInstancesWithDifferentCAs(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, tlsInstance(t, currentPassword), tlsInstance(t, nextPassword))
	require.NoError(t, f.client.Set(t.Context(), "before", "v", 0).Err())

	f.move(t)

	require.NoError(t, f.client.Set(t.Context(), "after", "v", 0).Err())
	require.True(t, f.next.server.Exists("after"))
	require.False(t, f.current.server.Exists("after"))
}

func TestSwitchReusesPooledTLSConnections(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, tlsInstance(t, currentPassword), plaintextInstance(t, nextPassword))
	require.NoError(t, f.client.Set(t.Context(), "warm", "v", 0).Err())
	opened := f.current.server.TotalConnectionCount()

	const commands = 20
	for range commands {
		require.NoError(t, f.client.Get(t.Context(), "warm").Err())
	}

	require.Equal(t, opened, f.current.server.TotalConnectionCount(), "an idle TLS connection must be reused, not dropped and redialled")
	require.Equal(t, uint32(1), f.client.PoolStats().TotalConns)
}

func TestSwitchReusesPooledTLSConnectionsToTheNextInstance(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, plaintextInstance(t, currentPassword), tlsInstance(t, nextPassword))
	f.move(t)
	require.NoError(t, f.client.Set(t.Context(), "warm", "v", 0).Err())
	opened := f.next.server.TotalConnectionCount()

	const commands = 20
	for range commands {
		require.NoError(t, f.client.Get(t.Context(), "warm").Err())
	}

	require.Equal(t, opened, f.next.server.TotalConnectionCount())
}

func TestSwitchWithTLSAuthenticatesInsideTheDial(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, tlsInstance(t, currentPassword), plaintextInstance(t, nextPassword))
	opts := f.client.Options()

	// Credentials read after the dial could belong to the other instance if a
	// move landed in between, so the client carries none.
	require.Empty(t, opts.Password)
	require.Nil(t, opts.CredentialsProvider)
	require.Nil(t, opts.CredentialsProviderContext)
	require.Nil(t, opts.StreamingCredentialsProvider)
}

func TestPlaintextSwitchKeepsTheClientCredentials(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, plaintextInstance(t, currentPassword), plaintextInstance(t, nextPassword))
	require.False(t, f.sw.dialAuthenticates)
	require.NotNil(t, f.client.Options().CredentialsProvider, "with no CA configured the client authenticates as it always has")
}

func TestDialUsesTheTLSAndPasswordOfTheInstanceItChose(t *testing.T) {
	t.Parallel()

	f := newTLSFixture(t, tlsInstance(t, currentPassword), plaintextInstance(t, nextPassword))
	f.move(t)

	// The dial chose the next instance, so the socket is plaintext and already
	// authenticated with the next instance's password.
	conn, err := f.sw.dial(t.Context(), "tcp", "ignored")
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, encrypted := conn.(*tls.Conn)
	require.False(t, encrypted)

	owner := redis.NewClient(&redis.Options{
		Dialer:     func(_ context.Context, _, _ string) (net.Conn, error) { return conn, nil },
		Protocol:   2,
		MaxRetries: -1,
	})
	t.Cleanup(func() { _ = owner.Close() })
	require.NoError(t, owner.Set(t.Context(), "k", "v", 0).Err(), "the socket must already be authenticated")
	require.True(t, f.next.server.Exists("k"))
}

func TestDialSendsTheHostNameInSNI(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	serverConfig := ca.ServerConfig(t, redistlstest.ServerOptions{IPAddresses: nil, DNSNames: nil, Expired: false})
	names := make(chan string, 16)
	serverConfig.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		names <- hello.ServerName
		return nil, nil
	}
	server := redistlstest.RunServer(t, serverConfig)
	server.RequireAuth(nextPassword)
	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	_, port, err := net.SplitHostPort(server.Addr())
	require.NoError(t, err)
	next := instance{server: server, target: Target{Addr: net.JoinHostPort("localhost", port), Password: nextPassword, TLS: config}}
	f := newTLSFixture(t, plaintextInstance(t, currentPassword), next)
	f.move(t)
	for len(names) > 0 {
		<-names // the startup check of the next instance
	}

	require.NoError(t, f.client.Set(t.Context(), "after", "v", 0).Err())
	require.Equal(t, "localhost", <-names, "a chain-only configuration still names the host it dialled")
}

func TestNextAuthenticationKeepsWithinTheDialDeadline(t *testing.T) {
	t.Parallel()

	// A next instance that accepts connections and never answers.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()

	f := newTLSFixture(t, tlsInstance(t, currentPassword), plaintextInstance(t, nextPassword))
	f.move(t)
	f.sw.next = Target{Addr: silent.Addr().String(), Password: nextPassword, TLS: nil}

	const budget = 100 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()

	started := time.Now()
	_, err = f.sw.dial(ctx, "tcp", "ignored")
	require.Error(t, err)
	require.Less(t, time.Since(started), 5*budget, "authentication must end with the dial's deadline, not its own timeout")
}

func TestRetireDoesNotWaitForTLSCloseNotify(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	serverConfig := ca.ServerConfig(t, redistlstest.ServerOptions{IPAddresses: nil, DNSNames: nil, Expired: false})
	clientConfig, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	// net.Pipe has no buffer: once the server stops reading, the client's
	// close_notify cannot be written.
	clientEnd, serverEnd := net.Pipe()
	t.Cleanup(func() { _ = serverEnd.Close() })
	server := tls.Server(serverEnd, serverConfig)
	handshook := make(chan error, 1)
	go func() { handshook <- server.HandshakeContext(t.Context()) }()

	encrypted := tls.Client(clientEnd, clientConfig)
	require.NoError(t, encrypted.HandshakeContext(t.Context()))
	require.NoError(t, <-handshook)

	f := newTLSFixture(t, plaintextInstance(t, currentPassword), plaintextInstance(t, nextPassword))
	tracked, _ := f.sw.track(encrypted)

	started := time.Now()
	tracked.retire()
	require.Less(t, time.Since(started), time.Second)
	require.True(t, tracked.closed.Load())
}

func TestStartFailsWhenTheNextInstanceIsSignedByAnotherCA(t *testing.T) {
	t.Parallel()

	current := plaintextInstance(t, currentPassword)
	require.NoError(t, current.server.Set(stateKey, valueCurrent))
	next := tlsInstance(t, nextPassword)
	other, err := redistls.ClientConfig(redistlstest.NewCA(t).PEM)
	require.NoError(t, err)
	next.target.TLS = other

	_, err = NewClient(t.Context(), slog.New(slog.DiscardHandler), &redis.Options{Addr: current.target.Addr, Password: currentPassword}, DefaultRole, next.target)
	require.ErrorContains(t, err, "check next redis instance")
	require.ErrorContains(t, err, "verify redis server certificate")
}

func TestStartFailsWhenTheCurrentInstanceIsSignedByAnotherCA(t *testing.T) {
	t.Parallel()

	current := tlsInstance(t, currentPassword)
	require.NoError(t, current.server.Set(stateKey, valueCurrent))
	next := plaintextInstance(t, nextPassword)
	other, err := redistls.ClientConfig(redistlstest.NewCA(t).PEM)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err = NewClient(ctx, slog.New(slog.DiscardHandler), &redis.Options{Addr: current.target.Addr, Password: currentPassword, TLSConfig: other}, DefaultRole, next.target)
	require.ErrorContains(t, err, "read redis switch keys")
}

func TestUnarmedClientUsesTheCallersTLSConfig(t *testing.T) {
	t.Parallel()

	current := tlsInstance(t, currentPassword)
	client, err := NewClient(t.Context(), slog.New(slog.DiscardHandler), &redis.Options{
		Addr:      current.target.Addr,
		Password:  currentPassword,
		TLSConfig: current.target.TLS,
	}, DefaultRole, Target{Addr: "", Password: "", TLS: nil})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.NoError(t, client.Set(t.Context(), "k", "v", 0).Err())
	require.True(t, current.server.Exists("k"))

	// A copy of its options, as the reply inbox makes, keeps TLS.
	copied := *client.Options()
	wrapped := Wrap(&copied)
	t.Cleanup(func() { _ = wrapped.Close() })
	require.NoError(t, wrapped.Get(t.Context(), "k").Err())
}

func TestWrapKeepsTLSForACopiedArmedClient(t *testing.T) {
	t.Parallel()

	current := tlsInstance(t, currentPassword)
	require.NoError(t, current.server.Set(stateKey, valueCurrent))
	next := tlsInstance(t, nextPassword)

	first, err := NewClient(t.Context(), slog.New(slog.DiscardHandler), &redis.Options{
		Addr:      current.target.Addr,
		Password:  currentPassword,
		TLSConfig: current.target.TLS,
	}, DefaultRole, next.target)
	require.NoError(t, err)
	t.Cleanup(func() { _ = first.Close() })

	copied := *first.Options()
	second := Wrap(&copied)
	t.Cleanup(func() { _ = second.Close() })

	require.NoError(t, second.Set(t.Context(), "k", "v", 0).Err())
	require.True(t, current.server.Exists("k"))

	require.NoError(t, current.server.Set(stateKey, movedPrefix+"run-1"))
	require.Eventually(t, func() bool {
		return second.Set(t.Context(), "after", "v", 0).Err() == nil && next.server.Exists("after")
	}, settle, 20*time.Millisecond)
}

//nolint:paralleltest // t.Setenv changes the process environment.
func TestNextFromEnvReadsTheCA(t *testing.T) {
	ca := redistlstest.NewCA(t)
	t.Setenv(EnvNextAddr, " 10.0.0.1:6378 ")
	t.Setenv(EnvNextPassword, nextPassword)
	t.Setenv(EnvNextCA, ca.PEM)

	next, err := NextFromEnv()
	require.NoError(t, err)
	require.Equal(t, "10.0.0.1:6378", next.Addr)
	require.Equal(t, nextPassword, next.Password)
	require.NotNil(t, next.TLS)
}

//nolint:paralleltest // t.Setenv changes the process environment.
func TestNextFromEnvIsPlaintextWithoutACA(t *testing.T) {
	t.Setenv(EnvNextAddr, "10.0.0.1:6379")

	next, err := NextFromEnv()
	require.NoError(t, err)
	require.Nil(t, next.TLS)
}

//nolint:paralleltest // t.Setenv changes the process environment.
func TestNextFromEnvRefusesABadCA(t *testing.T) {
	t.Setenv(EnvNextAddr, "10.0.0.1:6378")
	t.Setenv(EnvNextCA, "")

	_, err := NextFromEnv()
	require.ErrorIs(t, err, redistls.ErrNoCertificate)
	require.ErrorContains(t, err, EnvNextCA)
}
