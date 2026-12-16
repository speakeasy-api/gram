// Package redistls builds the client TLS configuration for a Redis instance
// that encrypts connections in transit, such as Memorystore for Redis with
// in-transit encryption.
//
// An instance is configured with the PEM text of the CA that signs its server
// certificate. A client of it uses TLS 1.2 or newer and accepts a server only
// if the certificate chain it presents verifies against that CA, and nothing
// else: the system trust store is not consulted.
//
// The names in the server certificate are not checked. Clients reach the
// instance by IP address, and Memorystore issues a CA per instance, so a
// certificate that chains to the configured CA already identifies the
// instance; whether its certificate also lists the IP address is not
// something a client may rely on. Everything else in the chain is verified:
// the signatures up to the CA, the validity period of each certificate, and
// that the server certificate may be used by a TLS server.
package redistls

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
)

// pemCertificate is the PEM block type of an X.509 certificate.
const pemCertificate = "CERTIFICATE"

// pemBegin starts every PEM block.
var pemBegin = []byte("-----BEGIN ")

// ErrNoCertificate is returned for a CA that holds no PEM certificate,
// including an empty one.
var ErrNoCertificate = errors.New("redis CA holds no PEM certificate")

// ClientConfig returns the TLS configuration of a client of an instance whose
// server certificate is signed by a CA in caPEM. caPEM holds one or more PEM
// certificates and nothing else; anything it cannot parse is an error, so a
// damaged CA fails at startup instead of when the first connection opens.
func ClientConfig(caPEM string) (*tls.Config, error) {
	roots, err := parseCA([]byte(caPEM))
	if err != nil {
		return nil, err
	}

	// InsecureSkipVerify only turns off the standard check, which would also
	// require the certificate to name the address dialled. VerifyConnection
	// runs on every handshake regardless and verifies the chain against roots.
	return &tls.Config{
		MinVersion:         tls.VersionTLS12,
		RootCAs:            roots,
		InsecureSkipVerify: true, //nolint:gosec // VerifyConnection verifies the chain against the instance's CA; only the name check is skipped.
		VerifyConnection:   verifyChain(roots),
	}, nil
}

// FromEnv returns the configuration for the CA in the environment variable
// name, or nil when the variable is unset. A variable that is set but empty is
// an error, not a request for plaintext. The error names the variable but
// never includes its value.
func FromEnv(name string) (*tls.Config, error) {
	caPEM, set := os.LookupEnv(name)
	if !set {
		return nil, nil
	}

	config, err := ClientConfig(caPEM)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return config, nil
}

// parseCA reads every certificate in caPEM. The text must be certificate
// blocks separated only by whitespace: pem.Decode skips text it cannot read,
// so each block is checked to start where the previous one ended, and every
// block start in the text must yield a certificate. Otherwise a damaged block
// beside a good one would pass startup and leave out the CA it held. Errors
// give the block number and a fixed reason, never text from the input.
func parseCA(caPEM []byte) (*x509.CertPool, error) {
	roots := x509.NewCertPool()
	found := 0

	rest := bytes.TrimSpace(caPEM)
	for len(rest) > 0 {
		if !bytes.HasPrefix(rest, pemBegin) {
			if found == 0 {
				return nil, ErrNoCertificate
			}
			return nil, fmt.Errorf("redis CA holds text after certificate %d that is not a PEM certificate", found)
		}

		block, after := pem.Decode(rest)
		// A block that cannot be decoded makes pem.Decode search past it, so
		// the next start found must be the one just checked.
		if block == nil || bytes.Count(rest[:len(rest)-len(after)], pemBegin) != 1 {
			return nil, fmt.Errorf("redis CA block %d is not a readable PEM block", found+1)
		}
		if block.Type != pemCertificate || len(block.Headers) > 0 {
			return nil, fmt.Errorf("redis CA block %d is not a certificate; only certificates are allowed", found+1)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("redis CA certificate %d cannot be parsed", found+1)
		}

		roots.AddCert(cert)
		found++
		rest = bytes.TrimSpace(after)
	}

	if found == 0 {
		return nil, ErrNoCertificate
	}
	return roots, nil
}

// verifyChain returns a check that the server's certificate chain verifies
// against roots for use by a TLS server. It ignores the names in the
// certificate.
func verifyChain(roots *x509.CertPool) func(tls.ConnectionState) error {
	return func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 {
			return errors.New("redis server presented no certificate")
		}

		intermediates := x509.NewCertPool()
		for _, cert := range state.PeerCertificates[1:] {
			intermediates.AddCert(cert)
		}

		_, err := state.PeerCertificates[0].Verify(x509.VerifyOptions{
			Roots:         roots,
			Intermediates: intermediates,
			KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
		if err != nil {
			return fmt.Errorf("verify redis server certificate against the configured CA: %w", err)
		}
		return nil
	}
}
