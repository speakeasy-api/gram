package remotesessions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/delegation"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens/upstreamtokenstest"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/stretchr/testify/require"
	"testing"
	"time"
)

// DelegationTestDatabase shares the package TestMain infrastructure with internal
// adapter tests; it is compiled only into the test binary.
var DelegationTestDatabase testenv.PostgresDBCloneFunc

// Production adapter regressions use the real repository. Private state-machine
// interleavings and in-memory CAS fixtures live with the delegation package.
type delegationAdapterFixture struct {
	db              *pgxpool.Pool
	enc             *encryption.Client
	tokens          *upstreamtokens.Tokens
	organizationID  string
	now             func() time.Time
	loadBinding     func(context.Context, string, uuid.UUID, uuid.UUID) (*FederatedProvider, error)
	loadProvider    func(context.Context, string, uuid.UUID, uuid.UUID) (*FederatedProvider, error)
	refreshIdentity func(context.Context, *FederatedProvider, string, string, string) (*FederatedRefreshResult, error)
	refreshPaused   func(context.Context, *FederatedProvider) bool
}

func (s *delegationAdapterFixture) service() *DelegationService {
	return &DelegationService{service: delegation.New(s.db, s.tokens, delegationDependencies(s.loadBinding, s.loadProvider, s.refreshIdentity, s.refreshPaused, func() time.Time { return s.now() }))}
}
func (s *delegationAdapterFixture) RetainVerifiedLogin(ctx context.Context, p *FederatedProvider, human string, i *FederatedIdentity, requested bool) error {
	return s.service().RetainVerifiedLogin(ctx, p, human, i, requested)
}
func (s *delegationAdapterFixture) Resolve(ctx context.Context, b DelegationBinding, a DelegationAuthorizer) (DelegationAssertion, error) {
	return s.service().Resolve(ctx, b, a)
}
func (s *delegationAdapterFixture) open(ctx context.Context, columns orgencryption.CopyColumns, v string) (string, error) {
	value, err := s.tokens.Open(ctx, nil, pgtype.Text{String: s.organizationID, Valid: true}, columns, upstreamtokens.Stored(pgtype.Text{String: v, Valid: true}))
	if err != nil {
		return "", fmt.Errorf("open delegation test credential: %w", err)
	}
	return value, nil
}

type delegationAdapterStore struct{ db *pgxpool.Pool }

func (s *delegationAdapterStore) load(ctx context.Context, b DelegationBinding) (repo.TrustedIssuerSession, error) {
	row, err := repo.New(s.db).GetTrustedDelegationCredential(ctx, repo.GetTrustedDelegationCredentialParams{OrganizationID: b.OrganizationID, ClientID: b.ClientID, IssuerID: b.IssuerID, SubjectUrn: urn.NewUserSubject(b.HumanID).String()})
	if err != nil {
		return repo.TrustedIssuerSession{}, fmt.Errorf("load delegation test credential: %w", err)
	}
	return row, nil
}

type delegationTestAuthority func(context.Context, DelegationBinding) error

func (f delegationTestAuthority) AuthorizeDelegation(ctx context.Context, b DelegationBinding) error {
	return f(ctx, b)
}
func delegationBinding(p *FederatedProvider, human string) DelegationBinding {
	return delegationProvider{p}.Binding(human)
}
func newDelegationUnitFixture(t *testing.T) (*delegationAdapterFixture, *delegationAdapterStore, *FederatedProvider, DelegationBinding, DelegationAuthorizer) {
	t.Helper()
	ctx := t.Context()
	require.NotNil(t, DelegationTestDatabase, "TestMain must provide the shared database clone factory")
	db, err := DelegationTestDatabase(t, "delegation_adapter")
	require.NoError(t, err)
	p := federatedFixture(t)
	b := delegationBinding(p, "human-test")
	fixtures := testrepo.New(db)
	require.NoError(t, fixtures.SeedDelegationLoaderOrganizationFixture(ctx, testrepo.SeedDelegationLoaderOrganizationFixtureParams{OrganizationID: b.OrganizationID, Name: "Test organization", Slug: "delegation-adapter"}))
	require.NoError(t, fixtures.InsertUserFixture(ctx, testrepo.InsertUserFixtureParams{ID: b.HumanID, Email: "delegation@example.test", DisplayName: "Test user"}))
	require.NoError(t, fixtures.CreateOrganizationUserRelationshipFixture(ctx, testrepo.CreateOrganizationUserRelationshipFixtureParams{OrganizationID: b.OrganizationID, UserID: pgtype.Text{String: b.HumanID, Valid: true}}))
	require.NoError(t, fixtures.SeedDelegationLoaderIssuerFixture(ctx, testrepo.SeedDelegationLoaderIssuerFixtureParams{
		ID: b.IssuerID, OrganizationID: pgtype.Text{String: b.OrganizationID, Valid: true}, Slug: "delegation-adapter", Issuer: p.issuer.Issuer,
		AuthorizationEndpoint: pgtype.Text{}, TokenEndpoint: pgtype.Text{}, JwksUri: pgtype.Text{},
	}))
	require.NoError(t, fixtures.SeedDelegationLoaderClientFixture(ctx, testrepo.SeedDelegationLoaderClientFixtureParams{
		ID: b.ClientID, OrganizationID: b.OrganizationID, RemoteSessionIssuerID: b.IssuerID, ClientID: "test-client", Scope: nil,
	}))
	require.NoError(t, fixtures.SeedDelegationUserSessionIssuerFixture(ctx, testrepo.SeedDelegationUserSessionIssuerFixtureParams{
		OrganizationID: pgtype.Text{String: b.OrganizationID, Valid: true}, Slug: "delegation-adapter",
		TrustedRemoteSessionIssuerID: uuid.NullUUID{UUID: b.IssuerID, Valid: true}, TrustedRemoteSessionClientID: uuid.NullUUID{UUID: b.ClientID, Valid: true},
	}))
	enc, err := encryption.NewWithBytes(bytes.Repeat([]byte{0x42}, 32))
	require.NoError(t, err)
	now := time.Now().UTC().Truncate(time.Microsecond)
	s := &delegationAdapterFixture{db: db, enc: enc, tokens: upstreamtokenstest.New(t, db, enc), organizationID: b.OrganizationID, now: func() time.Time { return now }}
	s.loadProvider = func(_ context.Context, org string, issuer, client uuid.UUID) (*FederatedProvider, error) {
		if org != p.organizationID || issuer != p.issuer.ID || client != p.client.ID {
			return nil, ErrFederatedConfiguration
		}
		return p, nil
	}
	s.loadBinding = s.loadProvider
	s.refreshIdentity = func(context.Context, *FederatedProvider, string, string, string) (*FederatedRefreshResult, error) {
		return nil, errors.New("unexpected refresh")
	}
	s.refreshPaused = func(context.Context, *FederatedProvider) bool { return false }
	allow := delegationTestAuthority(func(_ context.Context, got DelegationBinding) error {
		if got != b {
			return errors.New("not authorized")
		}
		return nil
	})
	return s, &delegationAdapterStore{db}, p, b, allow
}

func delegationLogin(p *FederatedProvider, now time.Time, id, refresh string, ttl time.Duration) *FederatedIdentity {
	return &FederatedIdentity{Issuer: p.issuer.Issuer, Subject: "secret-subject", Nonce: "secret-nonce", ExpiresAt: now.Add(ttl), credentials: &federatedCredentialState{value: EphemeralFederatedCredentials{idToken: id, refreshToken: refresh, receivedAt: now}}}
}
func delegationRenewal(p *FederatedProvider, now time.Time, id, refresh string) *FederatedRefreshResult {
	r := &FederatedRefreshResult{Credentials: FederatedRefreshCredentials{EphemeralFederatedCredentials: EphemeralFederatedCredentials{idToken: id, refreshToken: refresh, receivedAt: now}}}
	if id != "" {
		r.Identity = &FederatedIdentity{Issuer: p.issuer.Issuer, Subject: "secret-subject", ExpiresAt: now.Add(time.Hour)}
	}
	return r
}
func delegationPlain(t *testing.T, s *delegationAdapterFixture, columns orgencryption.CopyColumns, ciphertext string) string {
	t.Helper()
	plain, err := s.open(t.Context(), columns, ciphertext)
	require.NoError(t, err)
	return plain
}

func TestDelegationRetentionStoresSealedSecrets(t *testing.T) {
	t.Parallel()
	s, _, p, b, _ := newDelegationUnitFixture(t)
	require.NoError(t, s.RetainVerifiedLogin(t.Context(), p, b.HumanID, delegationLogin(p, s.now(), "secret-id", "secret-refresh", time.Hour), true))

	row, err := repo.New(s.db).GetTrustedDelegationCredential(t.Context(), repo.GetTrustedDelegationCredentialParams{OrganizationID: b.OrganizationID, ClientID: b.ClientID, IssuerID: b.IssuerID, SubjectUrn: urn.NewUserSubject(b.HumanID).String()})
	require.NoError(t, err)
	for _, value := range []struct {
		name    string
		columns orgencryption.CopyColumns
		stored  pgtype.Text
		plain   string
	}{
		{name: "identity assertion", columns: upstreamtokens.TrustedIssuerSessionIdentityAssertion, stored: row.IdentityAssertionOrgEncrypted, plain: "secret-id"},
		{name: "refresh token", columns: upstreamtokens.TrustedIssuerSessionRefreshToken, stored: row.RefreshTokenOrgEncrypted, plain: "secret-refresh"},
		{name: "upstream subject", columns: upstreamtokens.TrustedIssuerSessionUpstreamSubject, stored: row.UpstreamSubjectOrgEncrypted, plain: "secret-subject"},
		{name: "nonce", columns: upstreamtokens.TrustedIssuerSessionNonce, stored: row.NonceOrgEncrypted, plain: "secret-nonce"},
	} {
		require.True(t, value.stored.Valid, value.name)
		require.NotContains(t, value.stored.String, value.plain, "%s is stored sealed", value.name)
		require.Equal(t, value.plain, delegationPlain(t, s, value.columns, value.stored.String), value.name)
	}
}
