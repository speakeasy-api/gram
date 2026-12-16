package workloadidentity_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
	wirepo "github.com/speakeasy-api/gram/server/internal/workloadidentity/repo"
)

// A Claude Tag subject: the organization is fixed, the trailing agent id is
// minted per Slack channel and is what a wildcard rule covers.
const (
	fleetStem     = "wimse://identity.anthropic.com/org/org-abc/agent/"
	fleetRule     = fleetStem + "*"
	channelOne    = fleetStem + "agent-111"
	channelTwo    = fleetStem + "agent-222"
	otherOrgAgent = "wimse://identity.anthropic.com/org/org-zzz/agent/agent-111"
)

// seedAdmissionRule writes an admission with a match kind, through a fixture
// for the same reason seedAdmission uses one: writes belong to the management API.
func seedAdmissionRule(t *testing.T, conn *pgxpool.Pool, organizationID string, projectID uuid.NullUUID, issuerID uuid.UUID, subject string, kind workloadidentity.MatchKind) uuid.UUID {
	t.Helper()

	id, err := wirepo.New(conn).SeedWorkloadAdmissionRuleFixture(t.Context(), wirepo.SeedWorkloadAdmissionRuleFixtureParams{
		OrganizationID:   organizationID,
		ProjectID:        projectID,
		WorkloadIssuerID: issuerID,
		Subject:          subject,
		MatchKind:        string(kind),
	})
	require.NoError(t, err)

	return id
}

func seedAssignmentRule(t *testing.T, conn *pgxpool.Pool, organizationID string, issuerID uuid.UUID, subject string, kind workloadidentity.MatchKind, agentID uuid.UUID) uuid.UUID {
	t.Helper()

	id, err := wirepo.New(conn).SeedWorkloadAgentAssignmentRuleFixture(t.Context(), wirepo.SeedWorkloadAgentAssignmentRuleFixtureParams{
		OrganizationID:   organizationID,
		WorkloadIssuerID: issuerID,
		Subject:          subject,
		MatchKind:        string(kind),
		AgentID:          agentID,
	})
	require.NoError(t, err)

	return id
}

func allowWildcardAdmission(t *testing.T, conn *pgxpool.Pool, issuerID uuid.UUID, allow bool) {
	t.Helper()

	require.NoError(t, wirepo.New(conn).SetWorkloadIssuerAllowWildcardAdmissionFixture(t.Context(), wirepo.SetWorkloadIssuerAllowWildcardAdmissionFixtureParams{
		ID:                     issuerID,
		AllowWildcardAdmission: allow,
	}))
}

func TestIsAdmitted_WildcardAdmitsEveryChannelUnderIt(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAdmissionFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	seedAdmissionRule(t, conn, f.tenant.organizationID, organizationTier(), f.issuerID, fleetRule, workloadidentity.MatchKindWildcard)

	// The point of the feature: neither agent id was known when the rule was
	// written, and a recreated channel needs no new row.
	for _, subject := range []string{channelOne, channelTwo} {
		params := f.params()
		params.Subject = subject
		admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
		require.NoError(t, err)
		require.True(t, admitted, "subject %q should be admitted by the wildcard", subject)
		exact, err := workloadidentity.IsExactlyAdmitted(t.Context(), conn, params)
		require.NoError(t, err)
		require.False(t, exact)
	}
}

func TestIsAdmitted_WildcardDoesNotReachAnotherTenantOfTheSharedIssuer(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAdmissionFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	seedAdmissionRule(t, conn, f.tenant.organizationID, organizationTier(), f.issuerID, fleetRule, workloadidentity.MatchKindWildcard)

	// Every Anthropic organization's tokens come from the same issuer, so this is
	// the check that the wildcard pins one of them rather than trusting the issuer.
	params := f.params()
	params.Subject = otherOrgAgent
	admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.False(t, admitted)
}

// The Speakeasy organization boundary, which the test above does not cover: that one
// varies the WIMSE subject's Anthropic organization while both rows stay in one
// Speakeasy tenant. Here the subject matches the wildcard exactly and only the
// querying organization differs, so the row can only be refused by the
// organization predicate in the lookup.
func TestIsAdmitted_AWildcardNeverReachesAnotherGramOrganization(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAdmissionFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	seedAdmissionRule(t, conn, f.tenant.organizationID, organizationTier(), f.issuerID, fleetRule, workloadidentity.MatchKindWildcard)

	// A second Speakeasy tenant asking about a subject the first one's rule covers.
	other := newTenant(t, conn)
	params := f.params()
	params.OrganizationID = other.organizationID
	params.ProjectID = projectTier(other.projectID)
	params.Subject = channelOne

	admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.False(t, admitted, "a wildcard admitted one organization's subject for another organization")
}

// Clearing the issuer's permission must revoke wildcard rules already written, not
// merely stop new ones being created.
func TestIsAdmitted_WildcardIsInertWhenTheIssuerDoesNotPermitIt(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAdmissionFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	seedAdmissionRule(t, conn, f.tenant.organizationID, organizationTier(), f.issuerID, fleetRule, workloadidentity.MatchKindWildcard)

	params := f.params()
	params.Subject = channelOne
	admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.True(t, admitted)

	allowWildcardAdmission(t, conn, f.issuerID, false)

	admitted, err = workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.False(t, admitted, "clearing allow_wildcard_admission must revoke the existing wildcard rule")
}

// An exact row must keep matching exactly, so widening the query did not turn
// every stored subject into a wildcard.
func TestIsAdmitted_ExactStillRequiresTheWholeSubject(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAdmissionFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	seedAdmissionRule(t, conn, f.tenant.organizationID, organizationTier(), f.issuerID, fleetStem, workloadidentity.MatchKindExact)

	params := f.params()
	params.Subject = channelOne
	admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.False(t, admitted, "an exact rule holding the wildcard must not admit a longer subject")

	params.Subject = fleetStem
	admitted, err = workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.True(t, admitted)
}

func TestResolveAssignedAgent_WildcardAssignmentCoversTheFleet(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAssignmentFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	seedAssignmentRule(t, conn, f.tenant.organizationID, f.issuerID, fleetRule, workloadidentity.MatchKindWildcard, f.agentID)

	// The POC shape: every Claude Tag channel maps to one Speakeasy agent.
	for _, subject := range []string{channelOne, channelTwo} {
		params := f.params()
		params.Subject = subject
		agentID, ok, err := workloadidentity.ResolveAssignedAgent(t.Context(), conn, params)
		require.NoError(t, err)
		require.True(t, ok, "subject %q should resolve through the wildcard", subject)
		require.Equal(t, f.agentID, agentID)
	}
}

// Most specific wins, which is what lets one channel be pinned to a different
// agent while the rest of the fleet keeps the default.
func TestResolveAssignedAgent_ExactOverridesWildcard(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAssignmentFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	pinned := seedAgent(t, conn, f.tenant.organizationID)

	seedAssignmentRule(t, conn, f.tenant.organizationID, f.issuerID, fleetRule, workloadidentity.MatchKindWildcard, f.agentID)
	seedAssignmentRule(t, conn, f.tenant.organizationID, f.issuerID, channelOne, workloadidentity.MatchKindExact, pinned)

	params := f.params()
	params.Subject = channelOne
	agentID, ok, err := workloadidentity.ResolveAssignedAgent(t.Context(), conn, params)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, pinned, agentID, "the exact assignment must win over the wildcard")

	params.Subject = channelTwo
	agentID, ok, err = workloadidentity.ResolveAssignedAgent(t.Context(), conn, params)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, f.agentID, agentID, "an unpinned channel keeps the fleet default")
}

func TestResolveAssignedAgent_LongerWildcardWins(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAssignmentFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	narrower := seedAgent(t, conn, f.tenant.organizationID)

	seedAssignmentRule(t, conn, f.tenant.organizationID, f.issuerID, fleetRule, workloadidentity.MatchKindWildcard, f.agentID)
	seedAssignmentRule(t, conn, f.tenant.organizationID, f.issuerID, fleetStem+"agent-1*", workloadidentity.MatchKindWildcard, narrower)

	params := f.params()
	params.Subject = channelOne
	agentID, ok, err := workloadidentity.ResolveAssignedAgent(t.Context(), conn, params)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, narrower, agentID)

	params.Subject = channelTwo
	agentID, ok, err = workloadidentity.ResolveAssignedAgent(t.Context(), conn, params)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, f.agentID, agentID)
}

// Admission and assignment have to agree on the issuer's permission, or a
// subject admitted by wildcard resolves to no agent and is refused for the wrong
// reason.
func TestResolveAssignedAgent_WildcardIsInertWhenTheIssuerDoesNotPermitIt(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAssignmentFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, false)
	seedAssignmentRule(t, conn, f.tenant.organizationID, f.issuerID, fleetRule, workloadidentity.MatchKindWildcard, f.agentID)

	params := f.params()
	params.Subject = channelOne
	_, ok, err := workloadidentity.ResolveAssignedAgent(t.Context(), conn, params)
	require.NoError(t, err)
	require.False(t, ok)
}

func TestValidateSubjectRule(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		kind          workloadidentity.MatchKind
		subject       string
		allowWildcard bool
		wantErr       error
	}{
		{name: "exact is always allowed", kind: workloadidentity.MatchKindExact, subject: channelOne, allowWildcard: false, wantErr: nil},
		{name: "exact refuses a star, since the author meant a wildcard", kind: workloadidentity.MatchKindExact, subject: fleetRule, allowWildcard: true, wantErr: workloadidentity.ErrExactSubjectHasWildcard},
		{name: "wildcard needs the issuer to permit it", kind: workloadidentity.MatchKindWildcard, subject: fleetRule, allowWildcard: false, wantErr: workloadidentity.ErrWildcardNotPermitted},
		{name: "wildcard is allowed when the issuer permits it", kind: workloadidentity.MatchKindWildcard, subject: fleetRule, allowWildcard: true, wantErr: nil},

		// The whole point of requiring the terminator: a bare stem would match
		// the same subjects without saying so.
		{name: "a wildcard without its star is refused", kind: workloadidentity.MatchKindWildcard, subject: fleetStem, allowWildcard: true, wantErr: workloadidentity.ErrWildcardSuffixRequired},

		// An interior star would allow matching a suffix while leaving the middle
		// open, which is strictly more dangerous than a stem.
		{name: "an interior star is refused", kind: workloadidentity.MatchKindWildcard, subject: "wimse://identity.anthropic.com/org/*/agent/*", allowWildcard: true, wantErr: workloadidentity.ErrWildcardNotTerminal},

		// A bare star would admit every subject the issuer signs, which on a
		// shared issuer is every other tenant.
		{name: "a bare star is refused", kind: workloadidentity.MatchKindWildcard, subject: "*", allowWildcard: true, wantErr: workloadidentity.ErrWildcardStemEmpty},

		// Whitespace before the star stays part of the stem, so the rule matches
		// nothing while looking correct — and it is invisible in the field. The
		// dashboard warns about it, so refusing it here is what keeps the client
		// and the server on one grammar.
		{name: "whitespace before the star is refused", kind: workloadidentity.MatchKindWildcard, subject: fleetStem + " *", allowWildcard: true, wantErr: workloadidentity.ErrWildcardStemTrailingWhitespace},
		{name: "a tab before the star is refused too", kind: workloadidentity.MatchKindWildcard, subject: fleetStem + "\t*", allowWildcard: true, wantErr: workloadidentity.ErrWildcardStemTrailingWhitespace},

		{name: "empty subject matches nothing", kind: workloadidentity.MatchKindExact, subject: "", allowWildcard: true, wantErr: workloadidentity.ErrSubjectEmpty},

		// A longer subject verifies here and then fails at token exchange, where
		// it surfaces as a workload that authenticates and cannot get a session.
		// Refuse it on the write path instead, so the operator can act on it.
		{name: "a subject at the cap is accepted", kind: workloadidentity.MatchKindExact, subject: strings.Repeat("s", urn.MaxWorkloadExternalSubjectLength), allowWildcard: false, wantErr: nil},
		{name: "a subject one byte over the cap is refused", kind: workloadidentity.MatchKindExact, subject: strings.Repeat("s", urn.MaxWorkloadExternalSubjectLength+1), allowWildcard: false, wantErr: workloadidentity.ErrSubjectTooLong},

		// Measured on the stored value, terminator included.
		{name: "a wildcard rule is measured with its star", kind: workloadidentity.MatchKindWildcard, subject: strings.Repeat("s", urn.MaxWorkloadExternalSubjectLength) + "*", allowWildcard: true, wantErr: workloadidentity.ErrSubjectTooLong},
		{name: "unknown kind", kind: workloadidentity.MatchKind("regex"), subject: fleetRule, allowWildcard: true, wantErr: workloadidentity.ErrMatchKindUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := workloadidentity.ValidateSubjectRule(tc.kind, tc.subject, tc.allowWildcard)
			if tc.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}

func TestValidateSubjectRule_URISubjects(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		kind    workloadidentity.MatchKind
		subject string
		wantErr error
		// wantReason is the part of the message that tells the operator what
		// to fix.
		wantReason string
	}{
		{name: "a Claude Tag agent subject is accepted", kind: workloadidentity.MatchKindExact, subject: channelOne, wantErr: nil},
		{name: "the Claude Tag wildcard rule is accepted", kind: workloadidentity.MatchKindWildcard, subject: fleetRule, wantErr: nil},
		{name: "a SPIFFE ID is accepted", kind: workloadidentity.MatchKindExact, subject: "spiffe://td.example/ns/prod/sa/api", wantErr: nil},

		// A stem is a leading portion of an identifier, so it may stop inside
		// the trust domain.
		{name: "a stem that stops inside the trust domain is accepted", kind: workloadidentity.MatchKindWildcard, subject: "wimse://td.exa*", wantErr: nil},

		// Other formats stay opaque.
		{name: "a Kubernetes subject stays opaque", kind: workloadidentity.MatchKindExact, subject: "system:serviceaccount:pr-review:review-agent", wantErr: nil},
		{name: "a GitHub Actions subject stays opaque", kind: workloadidentity.MatchKindExact, subject: "repo:acme/deploy:ref:refs/heads/main", wantErr: nil},

		{name: "a query is refused", kind: workloadidentity.MatchKindExact, subject: "wimse://td.example/a?x=1", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a query or fragment is not allowed"},
		{name: "an empty query marker is refused", kind: workloadidentity.MatchKindExact, subject: "wimse://td.example/a?", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a query or fragment is not allowed"},
		{name: "a fragment is refused", kind: workloadidentity.MatchKindExact, subject: "spiffe://td.example/a#b", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a query or fragment is not allowed"},
		{name: "a port is refused", kind: workloadidentity.MatchKindExact, subject: "spiffe://td.example:8443/a", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a port is not allowed"},
		{name: "user information is refused", kind: workloadidentity.MatchKindExact, subject: "wimse://admin@td.example/a", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "user information is not allowed"},
		{name: "an empty trust domain is refused", kind: workloadidentity.MatchKindExact, subject: "wimse:///a", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a trust domain is required"},
		{name: "a missing authority is refused", kind: workloadidentity.MatchKindExact, subject: "wimse:td.example/a", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "wimse:// is required"},
		{name: "the scheme is matched case-insensitively", kind: workloadidentity.MatchKindExact, subject: "SPIFFE://td.example:8443/a", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a port is not allowed"},
		{name: "a malformed percent escape is refused", kind: workloadidentity.MatchKindExact, subject: "wimse://td.example/%ZZ", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "invalid URL escape"},
		{name: "a stem without a trust domain is refused", kind: workloadidentity.MatchKindWildcard, subject: "wimse://*", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a trust domain is required"},
		{name: "a stem with a port is refused", kind: workloadidentity.MatchKindWildcard, subject: "spiffe://td.example:*", wantErr: workloadidentity.ErrURISubjectMalformed, wantReason: "a port is not allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := workloadidentity.ValidateSubjectRule(tc.kind, tc.subject, true)
			if tc.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tc.wantErr)
			require.ErrorContains(t, err, tc.wantReason)
		})
	}
}

func TestWildcardStem(t *testing.T) {
	t.Parallel()

	// Mirrors what the lookup queries compute in SQL, so the two cannot drift.
	require.Equal(t, fleetStem, workloadidentity.WildcardStem(fleetRule))
}

func TestParseMatchKind(t *testing.T) {
	t.Parallel()

	// Empty is exact, matching the column default, so a caller that does not
	// care about matching does not have to name it.
	for _, value := range []string{"", "exact"} {
		kind, err := workloadidentity.ParseMatchKind(value)
		require.NoError(t, err)
		require.Equal(t, workloadidentity.MatchKindExact, kind)
	}

	kind, err := workloadidentity.ParseMatchKind("wildcard")
	require.NoError(t, err)
	require.Equal(t, workloadidentity.MatchKindWildcard, kind)

	_, err = workloadidentity.ParseMatchKind("glob")
	require.ErrorIs(t, err, workloadidentity.ErrMatchKindUnknown)
}

// A wildcard row whose value does not end in "*" is malformed: ValidateSubjectRule
// refuses it on write, but nothing in the database enforces the shape, and the
// lookup strips a last character unconditionally. Left unguarded, a row reading
// "repo:org" would be read as the stem "repo:or" and admit far more than it says.
func TestIsAdmitted_MalformedWildcardRowIsInertRatherThanWider(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAdmissionFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)

	// No terminator, so the unguarded query would compare against "repo:or".
	seedAdmissionRule(t, conn, f.tenant.organizationID, organizationTier(), f.issuerID, "repo:org", workloadidentity.MatchKindWildcard)

	params := f.params()
	for _, subject := range []string{"repo:organization-elsewhere", "repo:org", "repo:or"} {
		params.Subject = subject
		admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
		require.NoError(t, err)
		require.False(t, admitted, "a wildcard row with no terminator must admit nothing, not everything under its truncation: %q", subject)
	}
}

// A bare "*" would strip to an empty stem, which starts_with treats as leading
// every string — admitting every subject the issuer signs, every other tenant of
// a shared issuer included.
func TestIsAdmitted_BareStarAdmitsNothing(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	f := newAdmissionFixture(t, conn)
	allowWildcardAdmission(t, conn, f.issuerID, true)
	seedAdmissionRule(t, conn, f.tenant.organizationID, organizationTier(), f.issuerID, "*", workloadidentity.MatchKindWildcard)

	params := f.params()
	params.Subject = otherOrgAgent
	admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.False(t, admitted, `a bare "*" must admit nothing rather than every subject the issuer signs`)
}

// An organization-tier admission naming a project-tier issuer lets one project's
// trust decide an organization-wide admission. The write path refuses the pairing;
// this proves a row that reached the table another way is inert.
func TestIsAdmitted_OrganizationTierAdmissionCannotUseAProjectTierIssuer(t *testing.T) {
	t.Parallel()
	conn, err := infra.CloneTestDatabase(t, "testdb")
	require.NoError(t, err)
	tenant := newTenant(t, conn)

	projectIssuer := seedIssuer(t, conn, tenant.organizationID, projectTier(tenant.projectID), "project-ci", testIssuerURL, epoch)
	seedAdmissionRule(t, conn, tenant.organizationID, organizationTier(), projectIssuer, channelOne, workloadidentity.MatchKindExact)

	params := workloadidentity.AdmissionParams{
		OrganizationID:   tenant.organizationID,
		ProjectID:        projectTier(tenant.projectID),
		WorkloadIssuerID: projectIssuer,
		Subject:          channelOne,
	}
	admitted, err := workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.False(t, admitted, "an organization-tier admission must not be satisfied by a project-tier issuer")

	// The same issuer still works for an admission at its own tier, so the guard
	// narrows the pairing rather than disabling project-tier issuers.
	seedAdmissionRule(t, conn, tenant.organizationID, projectTier(tenant.projectID), projectIssuer, channelTwo, workloadidentity.MatchKindExact)
	params.Subject = channelTwo
	admitted, err = workloadidentity.IsAdmitted(t.Context(), conn, params)
	require.NoError(t, err)
	require.True(t, admitted)
}
