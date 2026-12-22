package clientsecrets

import (
	"context"
	"fmt"

	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
)

// IssuerHeaderColumns names the column of an issuer's static header values.
// They share the oauth-client-secrets data key: like a client secret, a header
// value is a credential Speakeasy presents to the authorization server.
// OrgColumn is bound into every ciphertext, so it must never change, and a
// header value never opens as a client secret or the reverse. There is no
// platform-key column.
var IssuerHeaderColumns = orgencryption.CopyColumns{
	UseCase:        orgencryption.UseCaseOAuthClientSecrets,
	PlatformColumn: "",
	OrgColumn:      "remote_session_issuer_headers.value_org_encrypted",
}

// SealIssuerHeader seals one static header value under the key of the
// organization the issuer belongs to, creating that key on the organization's
// first write. An issuer without an organization fails with ErrUnattributed:
// nothing seals a header under the platform key.
func (s *Secrets) SealIssuerHeader(ctx context.Context, dbtx repo.DBTX, organizationID string, plaintext []byte) (string, error) {
	if organizationID == "" {
		return "", ErrUnattributed
	}

	sealed, err := s.sealOrg(ctx, dbtx, organizationID, IssuerHeaderColumns, plaintext)
	if err != nil {
		return "", fmt.Errorf("issuer header: %w", err)
	}

	return sealed.String, nil
}

// OpenIssuerHeader opens one static header value with the key of the
// organization the issuer belongs to. It never falls back to the platform key,
// so a caller that gets an error must not send the request without the header.
func (s *Secrets) OpenIssuerHeader(ctx context.Context, db repo.DBTX, organizationID string, stored string) (string, error) {
	if organizationID == "" {
		return "", ErrUnattributed
	}

	decision, err := s.decide(ctx, db, organizationID)
	if err != nil {
		return "", fmt.Errorf("issuer header: %w", err)
	}

	plaintext, err := s.cipher.Open(ctx, decision, IssuerHeaderColumns, Stored(conv.ToPGTextEmpty(""), conv.ToPGText(stored)))
	if err != nil {
		return "", fmt.Errorf("open issuer header: %w", err)
	}

	return string(plaintext), nil
}
