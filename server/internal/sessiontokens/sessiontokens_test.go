package sessiontokens_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/sessiontokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type neverRevoked struct{}

func (neverRevoked) IsTokenRevoked(context.Context, string) (bool, error) { return false, nil }

type revoked struct{}

func (revoked) IsTokenRevoked(context.Context, string) (bool, error) { return true, nil }

type unavailableRevocationStore struct{}

func (unavailableRevocationStore) IsTokenRevoked(context.Context, string) (bool, error) {
	return false, errors.New("unavailable")
}

func TestSigner_MintAndValidateBearer(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	subject := urn.NewUserSubject("user-1")
	token, jti, err := signer.Mint(sessiontokens.MintParams{
		Subject:  subject,
		Audience: "platform-mcp",
		Issuer:   "https://example.test",
		Lifetime: time.Hour,
		ClientID: "client-abc",
	})
	require.NoError(t, err)

	session, err := signer.ValidateBearer(t.Context(), token, "platform-mcp", neverRevoked{})
	require.NoError(t, err)
	require.True(t, session.Valid())
	require.Equal(t, subject, session.Subject())
	require.Equal(t, jti, session.JTI())
	require.Equal(t, "client-abc", session.ClientID())
}

func TestValidatedSessionIsOpaqueAndZeroIsInvalid(t *testing.T) {
	t.Parallel()

	typeOf := reflect.TypeFor[sessiontokens.ValidatedSession]()
	for field := range typeOf.Fields() {
		require.False(t, field.IsExported(), "validated session field %s must remain private", field.Name)
	}

	var zero sessiontokens.ValidatedSession
	require.False(t, zero.Valid())
	require.Empty(t, zero.Subject())
	require.Empty(t, zero.JTI())
	require.Empty(t, zero.ClientID())
}

func TestSigner_ExactExpirationOverridesLifetime(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	expiresAt := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	token, _, err := signer.Mint(sessiontokens.MintParams{
		Subject:   urn.NewUserSubject("user-1"),
		Audience:  "platform-mcp",
		Issuer:    "https://example.test",
		Lifetime:  time.Hour,
		ExpiresAt: &expiresAt,
	})
	require.NoError(t, err)

	claims, err := signer.Validate(token, "platform-mcp")
	require.NoError(t, err)
	require.Equal(t, expiresAt, claims.ExpiresAt.Time)
}

func TestSigner_UsesProvidedJTI(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	jti := strings.Repeat("a", 43)
	token, mintedJTI, err := signer.Mint(sessiontokens.MintParams{
		Subject:  urn.NewUserSubject("user-1"),
		Audience: "platform-mcp",
		Issuer:   "https://example.test",
		Lifetime: time.Hour,
		ClientID: "client-abc",
		JTI:      jti,
	})
	require.NoError(t, err)
	require.Equal(t, jti, mintedJTI)

	session, err := signer.ValidateBearer(t.Context(), token, "platform-mcp", neverRevoked{})
	require.NoError(t, err)
	require.Equal(t, jti, session.JTI())
}

func TestSigner_RejectsInvalidProvidedJTI(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	_, _, err := signer.Mint(sessiontokens.MintParams{
		Subject:  urn.NewUserSubject("user-1"),
		Audience: "platform-mcp",
		Issuer:   "https://example.test",
		Lifetime: time.Hour,
		JTI:      "stable-jti",
	})
	require.ErrorContains(t, err, "supplied jti is invalid")
}

func TestSigner_GeneratesDistinctJTIs(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	params := sessiontokens.MintParams{Subject: urn.NewUserSubject("user-1"), Audience: "platform-mcp", Issuer: "https://example.test", Lifetime: time.Hour}
	_, firstJTI, err := signer.Mint(params)
	require.NoError(t, err)
	_, secondJTI, err := signer.Mint(params)
	require.NoError(t, err)
	require.NotEqual(t, firstJTI, secondJTI)
}

func TestSigner_VerifiedJTI(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	token, jti, err := signer.Mint(sessiontokens.MintParams{Subject: urn.NewUserSubject("user-1"), Audience: "platform-mcp", Issuer: "https://example.test", Lifetime: time.Hour})
	require.NoError(t, err)

	verifiedJTI, err := signer.VerifiedJTI(token)
	require.NoError(t, err)
	require.Equal(t, jti, verifiedJTI)
}

// VerifiedSubject reads the subject of a token that no longer validates, but
// only when Speakeasy signed it.
func TestSigner_VerifiedSubjectToleratesExpiryButNotForgery(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	subject := urn.NewWorkloadSubject(uuid.New(), "repo:acme/payments-api:ref:refs/heads/main")
	expiresAt := time.Now().Add(-time.Minute)
	token, _, err := signer.Mint(sessiontokens.MintParams{Subject: subject, Audience: "platform-mcp", Issuer: "https://example.test", ExpiresAt: &expiresAt})
	require.NoError(t, err)

	_, err = signer.ValidateBearer(t.Context(), token, "platform-mcp", neverRevoked{})
	require.Error(t, err)

	verified, audience, err := signer.VerifiedSubject(token)
	require.NoError(t, err)
	require.Equal(t, subject.String(), verified.String())
	require.Equal(t, jwt.ClaimStrings{"platform-mcp"}, audience)

	_, _, err = sessiontokens.NewSigner("other-secret").VerifiedSubject(token)
	require.Error(t, err)
}

func TestSigner_ValidateExactAudienceRejectsAdditionalAudience(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	claims := sessiontokens.SessionClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: urn.NewUserSubject("user-1").String(), Audience: jwt.ClaimStrings{"platform-mcp", "other-resource"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), ID: "jti-multiple-audiences"}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("test-jwt-secret"))
	require.NoError(t, err)

	_, err = signer.ValidateExactAudience(token, "platform-mcp")
	require.ErrorContains(t, err, "audience must exactly match")
}

func TestSigner_ValidateExactAudienceBearer(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	subject := urn.NewUserSubject("user-1")
	token, jti, err := signer.Mint(sessiontokens.MintParams{
		Subject:  subject,
		Audience: "https://example.test/mcp/target",
		Issuer:   "https://example.test/mcp/target",
		Lifetime: time.Hour,
		ClientID: "client-abc",
	})
	require.NoError(t, err)

	session, err := signer.ValidateExactAudienceBearer(t.Context(), token, "https://example.test/mcp/target", neverRevoked{})
	require.NoError(t, err)
	require.Equal(t, subject, session.Subject())
	require.Equal(t, jti, session.JTI())
	require.Equal(t, "client-abc", session.ClientID())

	_, err = signer.ValidateExactAudienceBearer(t.Context(), token, "https://example.test/mcp/sibling", neverRevoked{})
	require.ErrorIs(t, err, jwt.ErrTokenInvalidAudience)
}

func TestSigner_ValidateExactAudienceBearerRejectsAdditionalAudience(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	claims := sessiontokens.SessionClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: urn.NewUserSubject("user-1").String(), Audience: jwt.ClaimStrings{"https://example.test/mcp/target", "https://example.test/mcp/sibling"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), ID: "jti-multiple-audiences"}}
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("test-jwt-secret"))
	require.NoError(t, err)

	_, err = signer.ValidateExactAudienceBearer(t.Context(), token, "https://example.test/mcp/target", neverRevoked{})
	require.ErrorContains(t, err, "audience must exactly match")
}

func TestSigner_RejectsWrongAudience(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	token, _, err := signer.Mint(sessiontokens.MintParams{
		Subject:  urn.NewUserSubject("user-1"),
		Audience: "hosted-mcp",
		Issuer:   "https://example.test",
		Lifetime: time.Hour,
	})
	require.NoError(t, err)

	_, err = signer.ValidateBearer(t.Context(), token, "platform-mcp", neverRevoked{})
	require.Error(t, err)
}

func TestSigner_RejectsUnexpectedAlgorithmAndMissingRequiredClaims(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	claims := sessiontokens.SessionClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: urn.NewUserSubject("user-1").String(), Audience: jwt.ClaimStrings{"platform-mcp"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), ID: "jti-1"}}
	wrongAlgorithm := jwt.NewWithClaims(jwt.SigningMethodHS512, claims)
	wrongAlgorithmToken, err := wrongAlgorithm.SignedString([]byte("test-jwt-secret"))
	require.NoError(t, err)
	_, err = signer.ValidateBearer(t.Context(), wrongAlgorithmToken, "platform-mcp", neverRevoked{})
	require.ErrorIs(t, err, jwt.ErrTokenSignatureInvalid)

	missingExpiry := jwt.NewWithClaims(jwt.SigningMethodHS256, sessiontokens.SessionClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: urn.NewUserSubject("user-1").String(), Audience: jwt.ClaimStrings{"platform-mcp"}, ID: "jti-2"}})
	missingExpiryToken, err := missingExpiry.SignedString([]byte("test-jwt-secret"))
	require.NoError(t, err)
	_, err = signer.ValidateBearer(t.Context(), missingExpiryToken, "platform-mcp", neverRevoked{})
	require.ErrorIs(t, err, jwt.ErrTokenRequiredClaimMissing)

	missingJTI := jwt.NewWithClaims(jwt.SigningMethodHS256, sessiontokens.SessionClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: urn.NewUserSubject("user-1").String(), Audience: jwt.ClaimStrings{"platform-mcp"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}})
	missingJTIToken, err := missingJTI.SignedString([]byte("test-jwt-secret"))
	require.NoError(t, err)
	_, err = signer.ValidateBearer(t.Context(), missingJTIToken, "platform-mcp", neverRevoked{})
	require.ErrorContains(t, err, "missing jti claim")

	malformedSubject := jwt.NewWithClaims(jwt.SigningMethodHS256, sessiontokens.SessionClaims{RegisteredClaims: jwt.RegisteredClaims{Subject: "user:", Audience: jwt.ClaimStrings{"platform-mcp"}, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), ID: "jti-3"}})
	malformedSubjectToken, err := malformedSubject.SignedString([]byte("test-jwt-secret"))
	require.NoError(t, err)
	proof, err := signer.ValidateBearer(t.Context(), malformedSubjectToken, "platform-mcp", neverRevoked{})
	require.ErrorContains(t, err, "parse session subject")
	require.False(t, proof.Valid())
}

func TestSigner_FailsClosedOnRevocation(t *testing.T) {
	t.Parallel()

	signer := sessiontokens.NewSigner("test-jwt-secret")
	token, _, err := signer.Mint(sessiontokens.MintParams{
		Subject:  urn.NewUserSubject("user-1"),
		Audience: "platform-mcp",
		Issuer:   "https://example.test",
		Lifetime: time.Hour,
	})
	require.NoError(t, err)

	_, err = signer.ValidateBearer(t.Context(), token, "platform-mcp", revoked{})
	require.ErrorIs(t, err, sessiontokens.ErrTokenRevoked)

	// A store that cannot answer still fails the request closed, but it is not
	// the same outcome: callers key a "discard your token" challenge off the
	// revoked sentinel alone.
	_, err = signer.ValidateBearer(t.Context(), token, "platform-mcp", unavailableRevocationStore{})
	require.ErrorIs(t, err, sessiontokens.ErrRevocationUnavailable)
	require.NotErrorIs(t, err, sessiontokens.ErrTokenRevoked)
}
