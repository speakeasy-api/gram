package redistls_test

import (
	"crypto/tls"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/tunnel/redistls"
	"github.com/speakeasy-api/gram/tunnel/redistls/redistlstest"
)

// envCA is the variable the FromEnv tests set. It is not one the services
// read, so a test cannot change what another one connects to.
const envCA = "GRAM_REDISTLS_TEST_CA"

func client(t *testing.T, addr string, config *tls.Config) *redis.Client {
	t.Helper()

	c := redis.NewClient(&redis.Options{Addr: addr, TLSConfig: config, MaxRetries: -1, DialTimeout: time.Second})
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestClientConfigRequiresTLS12AndTrustsOnlyTheCA(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	require.Equal(t, uint16(tls.VersionTLS12), config.MinVersion)
	require.NotNil(t, config.RootCAs)
	require.NotNil(t, config.VerifyConnection, "the chain must be verified even though the name check is skipped")
}

func TestClientConnectsToATLSServerSignedByTheCA(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	// The certificate names no address, as a client dialling by IP may meet.
	server := ca.RunServer(t)

	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	c := client(t, server.Addr(), config)
	require.NoError(t, c.Set(t.Context(), "k", "v", 0).Err())
	require.True(t, server.Exists("k"))
}

func TestClientAcceptsAnyOfSeveralCAs(t *testing.T) {
	t.Parallel()

	// During a CA rotation an instance publishes the old and the new CA.
	old := redistlstest.NewCA(t)
	current := redistlstest.NewCA(t)
	server := current.RunServer(t)

	config, err := redistls.ClientConfig(old.PEM + current.PEM)
	require.NoError(t, err)

	require.NoError(t, client(t, server.Addr(), config).Ping(t.Context()).Err())
}

func TestClientConfigAcceptsCRLFAndBlankLinesBetweenCertificates(t *testing.T) {
	t.Parallel()

	old := redistlstest.NewCA(t)
	current := redistlstest.NewCA(t)
	server := current.RunServer(t)

	bundle := "\n" + old.PEM + "\r\n\n" + strings.ReplaceAll(current.PEM, "\n", "\r\n") + "\n"
	config, err := redistls.ClientConfig(bundle)
	require.NoError(t, err)

	require.NoError(t, client(t, server.Addr(), config).Ping(t.Context()).Err())
}

func TestClientRefusesAServerSignedByAnotherCA(t *testing.T) {
	t.Parallel()

	trusted := redistlstest.NewCA(t)
	other := redistlstest.NewCA(t)
	server := other.RunServer(t)

	config, err := redistls.ClientConfig(trusted.PEM)
	require.NoError(t, err)

	err = client(t, server.Addr(), config).Set(t.Context(), "k", "v", 0).Err()
	require.ErrorContains(t, err, "verify redis server certificate")
	require.False(t, server.Exists("k"))
}

func TestClientRefusesAnExpiredServerCertificate(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	server := redistlstest.RunServer(t, ca.ServerConfig(t, redistlstest.ServerOptions{IPAddresses: nil, DNSNames: nil, Expired: true}))

	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	err = client(t, server.Addr(), config).Ping(t.Context()).Err()
	require.ErrorContains(t, err, "verify redis server certificate")
}

func TestClientIgnoresTheNamesInTheServerCertificate(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	// A certificate for another address and another host name still identifies
	// the instance: only its CA signs certificates.
	server := redistlstest.RunServer(t, ca.ServerConfig(t, redistlstest.ServerOptions{
		IPAddresses: []net.IP{net.ParseIP("10.9.9.9")},
		DNSNames:    []string{"elsewhere.invalid"},
		Expired:     false,
	}))

	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	require.NoError(t, client(t, server.Addr(), config).Ping(t.Context()).Err())
}

func TestPlaintextClientCannotTalkToATLSServer(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	server := ca.RunServer(t)

	err := client(t, server.Addr(), nil).Ping(t.Context()).Err()
	require.Error(t, err)
}

func TestTLSClientCannotTalkToAPlaintextServer(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	server := miniredis.RunT(t)

	config, err := redistls.ClientConfig(ca.PEM)
	require.NoError(t, err)

	err = client(t, server.Addr(), config).Set(t.Context(), "k", "v", 0).Err()
	require.Error(t, err)
	require.False(t, server.Exists("k"))
}

func TestClientConfigRejectsBadCAs(t *testing.T) {
	t.Parallel()

	ca := redistlstest.NewCA(t)
	block := strings.TrimSpace(ca.PEM)
	body := strings.TrimSuffix(strings.TrimPrefix(block, "-----BEGIN CERTIFICATE-----"), "-----END CERTIFICATE-----")

	cases := []struct {
		name string
		pem  string
		want string
	}{
		{name: "empty", pem: "", want: "no PEM certificate"},
		{name: "whitespace", pem: " \n\t", want: "no PEM certificate"},
		{name: "not pem", pem: "not a certificate", want: "no PEM certificate"},
		{name: "private key", pem: "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n", want: "only certificates are allowed"},
		{name: "label not echoed", pem: "-----BEGIN SENTINEL-----\nAAAA\n-----END SENTINEL-----\n", want: "block 1 is not a certificate"},
		{name: "headers", pem: "-----BEGIN CERTIFICATE-----\nProc-Type: 4,ENCRYPTED\n\n" + strings.TrimSpace(body) + "\n-----END CERTIFICATE-----\n", want: "block 1 is not a certificate"},
		{name: "damaged certificate", pem: "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n", want: "certificate 1 cannot be parsed"},
		{name: "damaged block before a good one", pem: "-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n" + ca.PEM, want: "block 1 is not a readable PEM block"},
		{name: "good block before a damaged one", pem: ca.PEM + "-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n", want: "block 2 is not a readable PEM block"},
		{name: "text before", pem: "junk\n" + ca.PEM, want: "no PEM certificate"},
		{name: "text between", pem: ca.PEM + "junk\n" + ca.PEM, want: "not a PEM certificate"},
		{name: "trailing text", pem: ca.PEM + "junk", want: "not a PEM certificate"},
		{name: "truncated", pem: "-----BEGIN CERTIFICATE-----" + body, want: "block 1 is not a readable PEM block"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			config, err := redistls.ClientConfig(tc.pem)
			require.Nil(t, config)
			require.ErrorContains(t, err, tc.want)
			if quoted := strings.TrimSpace(tc.pem); quoted != "" {
				require.NotContains(t, err.Error(), quoted, "an error must not quote the CA")
			}
			require.NotContains(t, err.Error(), "SENTINEL")
		})
	}
}

//nolint:paralleltest // t.Setenv changes the process environment.
func TestFromEnvIsPlaintextWhenUnset(t *testing.T) {
	config, err := redistls.FromEnv(envCA)
	require.NoError(t, err)
	require.Nil(t, config)
}

//nolint:paralleltest // t.Setenv changes the process environment.
func TestFromEnvRefusesASetButEmptyCA(t *testing.T) {
	t.Setenv(envCA, "")

	config, err := redistls.FromEnv(envCA)
	require.Nil(t, config)
	require.ErrorIs(t, err, redistls.ErrNoCertificate)
	require.ErrorContains(t, err, envCA)
}

//nolint:paralleltest // t.Setenv changes the process environment.
func TestFromEnvReadsTheCA(t *testing.T) {
	ca := redistlstest.NewCA(t)
	server := ca.RunServer(t)
	t.Setenv(envCA, ca.PEM)

	config, err := redistls.FromEnv(envCA)
	require.NoError(t, err)
	require.NoError(t, client(t, server.Addr(), config).Ping(t.Context()).Err())
}
