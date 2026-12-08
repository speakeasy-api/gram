package workloadpolicy_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/workload_identities"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
)

// A legacy API key passes the workload:write check without holding it, so the
// project it names is its only limit. The organization tier applies to every
// project, so each write that would change it is refused.
func TestLegacyAPIKey_CannotChangeTheOrganizationTier(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, ti *testInstance, issuerID, admissionID, agentID string) error
	}{
		{name: "register issuer", write: func(ctx context.Context, ti *testInstance, _, _, _ string) error {
			_, err := ti.service.RegisterIssuer(ctx, &gen.RegisterIssuerPayload{
				SessionToken:           nil,
				ApikeyToken:            nil,
				ProjectSlugInput:       nil,
				Name:                   "GitHub Actions",
				Issuer:                 githubIssuer,
				JwksURI:                githubJWKS,
				Description:            nil,
				AllowWildcardAdmission: nil,
				Tags:                   nil,
				ProjectScoped:          false,
			})
			return refusal(err)
		}},
		{name: "update issuer", write: func(ctx context.Context, ti *testInstance, issuerID, _, _ string) error {
			payload := updatePayload(issuerID)
			payload.JwksURI = new("https://issuer.attacker.example/.well-known/jwks.json")
			_, err := ti.service.UpdateIssuer(ctx, payload)
			return refusal(err)
		}},
		{name: "withdraw issuer", write: func(ctx context.Context, ti *testInstance, issuerID, _, _ string) error {
			_, err := ti.service.WithdrawIssuer(ctx, &gen.WithdrawIssuerPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil, ID: issuerID, CheckExpectedRules: nil, ExpectedRules: nil})
			return refusal(err)
		}},
		{name: "admit subject", write: func(ctx context.Context, ti *testInstance, _, _, agentID string) error {
			_, err := ti.service.AdmitSubject(ctx, &gen.AdmitSubjectPayload{
				SessionToken:     nil,
				ApikeyToken:      nil,
				ProjectSlugInput: nil,
				Issuer:           anthropicIssuer,
				Subject:          fleetStem + "agent-222",
				MatchKind:        string(workloadidentity.MatchKindExact),
				Name:             nil,
				Tags:             nil,
				AgentID:          agentID,
				ProjectScoped:    false,
			})
			return refusal(err)
		}},
		{name: "update subject", write: func(ctx context.Context, ti *testInstance, _, admissionID, _ string) error {
			payload := updateSubjectPayload(admissionID)
			payload.Name = new("Renamed by a key")
			_, err := ti.service.UpdateSubject(ctx, payload)
			return refusal(err)
		}},
		{name: "withdraw subject", write: func(ctx context.Context, ti *testInstance, _, admissionID, _ string) error {
			_, err := ti.service.WithdrawSubject(ctx, &gen.WithdrawSubjectPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil, ID: admissionID})
			return refusal(err)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestService(t)
			registered := registerAnthropic(t, ctx, ti, true)
			agentID := newAgent(t, ctx, ti, "claude-tag-poc")
			admission := admitLabelled(t, ctx, ti, agentID)
			before, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
			require.NoError(t, err)

			err = tc.write(asAPIKey(t, ctx), ti, registered.Issuers[0].ID, admission.ID, agentID.String())
			requireOopsCode(t, err, oops.CodeForbidden)

			after, err := ti.service.List(ctx, &gen.ListPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
			require.NoError(t, err)
			require.Equal(t, before, after, "the refused write changed the organization tier")
		})
	}
}

// refusal wraps a write's error for wrapcheck. requireOopsCode reads the code
// through it.
func refusal(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("write with a legacy api key: %w", err)
}

// The project tier stays inside the key's project binding, so a legacy key
// keeps registering and withdrawing its own project's issuer.
func TestLegacyAPIKey_KeepsItsProjectTier(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	issuer := registerProjectGitHub(t, ctx, ti)
	require.Equal(t, ti.projectID.String(), issuer.ProjectID)

	payload := updatePayload(issuer.ID)
	payload.Description = new("Deploy jobs")
	_, err := ti.service.UpdateIssuer(asAPIKey(t, ctx), payload)
	require.NoError(t, err)

	_, err = ti.service.WithdrawIssuer(asAPIKey(t, ctx), &gen.WithdrawIssuerPayload{SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil, ID: issuer.ID, CheckExpectedRules: nil, ExpectedRules: nil})
	require.NoError(t, err)
}

// admitInProject admits a subject under the organization-tier Claude Tag
// issuer at the project tier. A session selects the project with
// projectSlug; a legacy key names its own and passes nil.
func admitInProject(ctx context.Context, ti *testInstance, projectSlug *string, subject string, matchKind workloadidentity.MatchKind, agentID uuid.UUID) (*gen.AdmittedWorkloadSubjectPolicy, error) {
	policy, err := ti.service.AdmitSubject(ctx, &gen.AdmitSubjectPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: projectSlug,
		Issuer:           anthropicIssuer,
		Subject:          subject,
		MatchKind:        string(matchKind),
		Name:             nil,
		Tags:             nil,
		AgentID:          agentID.String(),
		ProjectScoped:    true,
	})
	return policy, refusal(err)
}

// agentFor is the agent the token endpoint hands a workload presenting subject
// under issuerID, whichever admission admitted it.
func agentFor(t *testing.T, ctx context.Context, ti *testInstance, issuerID string, subject string) uuid.UUID {
	t.Helper()

	agentID, ok, err := workloadidentity.ResolveAssignedAgent(ctx, ti.conn, workloadidentity.AssignmentParams{
		OrganizationID:   ti.orgID,
		WorkloadIssuerID: uuid.MustParse(issuerID),
		Subject:          subject,
	})
	require.NoError(t, err)
	require.True(t, ok, "the workload has no agent assigned")

	return agentID
}

// The agent assignment is resolved with no project boundary, so a project-tier
// admission under an organization-tier issuer must not repoint the agent of a
// workload the organization tier admitted, whether through the same tuple or
// by outranking a wildcard rule.
func TestLegacyAPIKey_CannotAdmitOverAnOrganizationTierWorkload(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		orgRule   string
		orgKind   workloadidentity.MatchKind
		keyRule   string
		keyKind   workloadidentity.MatchKind
		workloads []string
	}{
		{name: "same exact subject", orgRule: channelOne, orgKind: workloadidentity.MatchKindExact, keyRule: channelOne, keyKind: workloadidentity.MatchKindExact, workloads: []string{channelOne}},
		{name: "exact subject under an organization wildcard", orgRule: fleetStem + "*", orgKind: workloadidentity.MatchKindWildcard, keyRule: channelOne, keyKind: workloadidentity.MatchKindExact, workloads: []string{channelOne}},
		{name: "longer wildcard under an organization wildcard", orgRule: fleetStem + "*", orgKind: workloadidentity.MatchKindWildcard, keyRule: fleetStem + "agent-1*", keyKind: workloadidentity.MatchKindWildcard, workloads: []string{channelOne}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestService(t)
			registered := registerAnthropic(t, ctx, ti, true)
			issuerID := registered.Issuers[0].ID
			orgAgent := newAgent(t, ctx, ti, "organization-agent")
			keyAgent := newAgent(t, ctx, ti, "key-agent")

			_, err := admit(t, ctx, ti, tc.orgRule, string(tc.orgKind), orgAgent)
			require.NoError(t, err)

			_, err = admitInProject(asAPIKey(t, ctx), ti, nil, tc.keyRule, tc.keyKind, keyAgent)
			requireOopsCode(t, err, oops.CodeForbidden)

			for _, workload := range tc.workloads {
				require.Equal(t, orgAgent, agentFor(t, ctx, ti, issuerID, workload),
					"the refused admission changed the agent of an organization-tier workload")
			}
		})
	}
}

// A project-tier rule that no admission outside the project overlaps stays
// open to a legacy key, even under an organization-tier issuer.
func TestLegacyAPIKey_AdmitsASubjectOnlyItsProjectUses(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	registered := registerAnthropic(t, ctx, ti, true)
	issuerID := registered.Issuers[0].ID
	orgAgent := newAgent(t, ctx, ti, "organization-agent")
	keyAgent := newAgent(t, ctx, ti, "key-agent")

	_, err := admit(t, ctx, ti, fleetStem+"agent-1*", string(workloadidentity.MatchKindWildcard), orgAgent)
	require.NoError(t, err)

	other := fleetStem + "agent-222"
	_, err = admitInProject(asAPIKey(t, ctx), ti, nil, other, workloadidentity.MatchKindExact, keyAgent)
	require.NoError(t, err)

	require.Equal(t, keyAgent, agentFor(t, ctx, ti, issuerID, other))
	require.Equal(t, orgAgent, agentFor(t, ctx, ti, issuerID, channelOne))
}

// UpdateSubject repoints the assignment the whole tuple shares, so a legacy
// key may relabel its project's admission but not reassign the agent of a
// tuple the organization tier admits as well.
func TestLegacyAPIKey_CannotReassignASharedAssignment(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	registered := registerAnthropic(t, ctx, ti, true)
	issuerID := registered.Issuers[0].ID
	orgAgent := newAgent(t, ctx, ti, "organization-agent")
	keyAgent := newAgent(t, ctx, ti, "key-agent")

	admitLabelled(t, ctx, ti, orgAgent)
	policy, err := admitInProject(ctx, ti, selectedProject(t, ctx, ti), channelOne, workloadidentity.MatchKindExact, orgAgent)
	require.NoError(t, err)

	var projectTier string
	for _, admission := range policy.Admissions {
		if admission.ProjectID != "" {
			projectTier = admission.ID
		}
	}
	require.NotEmpty(t, projectTier)

	reassign := updateSubjectPayload(projectTier)
	reassign.AgentID = new(keyAgent.String())
	_, err = ti.service.UpdateSubject(asAPIKey(t, ctx), reassign)
	requireOopsCode(t, refusal(err), oops.CodeForbidden)
	require.Equal(t, orgAgent, agentFor(t, ctx, ti, issuerID, channelOne))

	relabel := updateSubjectPayload(projectTier)
	relabel.Name = new("Project deploy channel")
	_, err = ti.service.UpdateSubject(asAPIKey(t, ctx), relabel)
	require.NoError(t, err)
}

// A redeemed join token admits a device at the organization tier, so a legacy
// key cannot issue one, even for an agent its creator owns.
func TestLegacyAPIKey_CannotCreateADeviceJoinToken(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	agentID := newAgent(t, ctx, ti, "owned-agent")

	_, err := ti.service.CreateDeviceJoinToken(asAPIKey(t, ctx), &gen.CreateDeviceJoinTokenPayload{
		AgentID:          agentID.String(),
		ExpiresInSeconds: 3600,
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: nil,
	})
	requireOopsCode(t, refusal(err), oops.CodeForbidden)

	createJoinToken(t, ctx, ti, agentID)
}
