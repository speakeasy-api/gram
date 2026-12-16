// Package redistlstest issues throwaway CAs and server certificates for tests
// of Redis clients that use TLS.
package redistlstest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/require"
)

// validity is how long the certificates are valid on either side of now. A
// test never runs for long; the hour before now absorbs clock skew.
const validity = time.Hour

// CA is a certificate authority that signs server certificates.
type CA struct {
	// PEM is the CA certificate in PEM form, as a client is configured with.
	PEM string

	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

// NewCA returns a new self-signed CA.
func NewCA(t *testing.T) *CA {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	now := time.Now()
	template := &x509.Certificate{
		SerialNumber:          serial(t),
		Subject:               pkix.Name{CommonName: "redis test CA"},
		NotBefore:             now.Add(-validity),
		NotAfter:              now.Add(validity),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)

	return &CA{
		PEM:  string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		cert: cert,
		key:  key,
	}
}

// ServerOptions describes the server certificate a CA issues.
type ServerOptions struct {
	// IPAddresses are the IP subject alternative names. None means the
	// certificate names no address, so a client that checked names would
	// refuse it.
	IPAddresses []net.IP

	// DNSNames are the DNS subject alternative names.
	DNSNames []string

	// Expired makes the certificate's validity period end before now.
	Expired bool
}

// ServerConfig returns a server TLS configuration whose certificate this CA
// signed.
func (ca *CA) ServerConfig(t *testing.T, opts ServerOptions) *tls.Config {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	now := time.Now()
	notAfter := now.Add(validity)
	if opts.Expired {
		notAfter = now.Add(-time.Minute)
	}
	template := &x509.Certificate{
		SerialNumber: serial(t),
		Subject:      pkix.Name{CommonName: "redis test server"},
		NotBefore:    now.Add(-validity),
		NotAfter:     notAfter,
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  opts.IPAddresses,
		DNSNames:     opts.DNSNames,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	require.NoError(t, err)

	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{{
			Certificate: [][]byte{der},
			PrivateKey:  key,
		}},
	}
}

// RunServer starts a miniredis instance that accepts only TLS, presenting a
// certificate this CA signed that names no address. It is closed when the
// test ends.
func (ca *CA) RunServer(t *testing.T) *miniredis.Miniredis {
	t.Helper()

	return RunServer(t, ca.ServerConfig(t, ServerOptions{IPAddresses: nil, DNSNames: nil, Expired: false}))
}

// RunServer starts a miniredis instance that accepts only TLS with config. It
// is closed when the test ends.
func RunServer(t *testing.T, config *tls.Config) *miniredis.Miniredis {
	t.Helper()

	server, err := miniredis.RunTLS(config)
	require.NoError(t, err)
	t.Cleanup(server.Close)

	return server
}

func serial(t *testing.T) *big.Int {
	t.Helper()

	// 128 random bits, as RFC 5280 recommends for serial numbers.
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	require.NoError(t, err)
	return n
}
