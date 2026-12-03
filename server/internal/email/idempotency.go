package email

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/speakeasy-api/gram/server/internal/conv"
)

// RecipientIdempotencyKey builds a 64-character SHA-256 hex digest suitable
// for provider idempotency keys (Loops caps keys at 100 characters). Parts are
// separated by NUL bytes so distinct tuples cannot collide, and recipient
// matching is case-insensitive and whitespace-trimmed.
func RecipientIdempotencyKey(recipient string, parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(part))
		_, _ = h.Write([]byte{0})
	}
	_, _ = h.Write([]byte(conv.NormalizeEmail(recipient)))
	return hex.EncodeToString(h.Sum(nil))
}
