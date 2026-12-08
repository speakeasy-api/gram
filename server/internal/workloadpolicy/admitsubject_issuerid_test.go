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

func registerNamed(t *testing.T, ctx context.Context, ti *testInstance, name, issuer string, projectScoped bool) string {
	t.Helper()

	policy, err := ti.service.RegisterIssuer(ctx, &gen.RegisterIssuerPayload{
		SessionToken:           nil,
		ApikeyToken:            nil,
		ProjectSlugInput:       projectSlug(t, ctx, ti, projectScoped),
		Name:                   name,
		Issuer:                 issuer,
		JwksURI:                anthropicJWKS,
		Description:            nil,
		AllowWildcardAdmission: new(true),
		AllowAssertionReuse:    nil,
		Tags:                   nil,
		ProjectScoped:          projectScoped,
	})
	require.NoError(t, err)

	require.NotNil(t, policy.IssuerID)
	registered := 0
	for _, issuer := range policy.Issuers {
		if issuer.ID == *policy.IssuerID {
			registered++
			require.Equal(t, name, issuer.Name)
		}
	}
	require.Equal(t, 1, registered, "the result names the issuer it registered")

	return *policy.IssuerID
}

// projectSlug selects the test project explicitly when the write is
// project-scoped, as the tier requires.
func projectSlug(t *testing.T, ctx context.Context, ti *testInstance, projectScoped bool) *string {
	t.Helper()
	if !projectScoped {
		return nil
	}
	return selectedProject(t, ctx, ti)
}

func admitUnder(t *testing.T, ctx context.Context, ti *testInstance, issuer string, issuerID *string, projectScoped bool, agentID uuid.UUID) (*gen.AdmittedWorkloadSubjectPolicy, error) {
	t.Helper()

	policy, err := ti.service.AdmitSubject(ctx, &gen.AdmitSubjectPayload{
		SessionToken:     nil,
		ApikeyToken:      nil,
		ProjectSlugInput: projectSlug(t, ctx, ti, projectScoped),
		Issuer:           issuer,
		IssuerID:         issuerID,
		Subject:          channelOne,
		MatchKind:        string(workloadidentity.MatchKindExact),
		Name:             nil,
		Tags:             nil,
		AgentID:          agentID.String(),
		ProjectScoped:    projectScoped,
	})
	if err != nil {
		return nil, fmt.Errorf("admit subject: %w", err)
	}

	return policy, nil
}

func TestAdmitSubject_ReturnsTheAdmissionAndIssuerItCreated(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	issuerID := registerNamed(t, ctx, ti, "Claude Tag", anthropicIssuer, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	policy, err := admitUnder(t, ctx, ti, anthropicIssuer, nil, false, agentID)
	require.NoError(t, err)

	admission := onlyAdmission(t, policy.Admissions)
	require.Equal(t, admission.ID, *policy.AdmissionID)
	require.Equal(t, issuerID, *policy.WorkloadIssuerID)
}

func TestAdmitSubject_IssuerIDRefusesOneOfTwoRowsSharingAURL(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerNamed(t, ctx, ti, "Zulu", anthropicIssuer, true)
	alpha := registerNamed(t, ctx, ti, "Alpha", anthropicIssuer, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	// Verification picks one of the two; a rule under the other is never read.
	_, err := admitUnder(t, ctx, ti, anthropicIssuer, &alpha, true, agentID)
	requireOopsCode(t, err, oops.CodeInvalid)
	require.Contains(t, err.Error(), "same tier")
}

func TestAdmitSubject_IssuerIDIgnoresTheOtherTiersRow(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerNamed(t, ctx, ti, "Claude Tag", anthropicIssuer, false)
	project := registerNamed(t, ctx, ti, "Claude Tag", anthropicIssuer, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	// The project's row takes precedence over the organization's in that
	// project, so the two are not ambiguous.
	policy, err := admitUnder(t, ctx, ti, anthropicIssuer, &project, true, agentID)
	require.NoError(t, err)
	require.Equal(t, project, *policy.WorkloadIssuerID)
}

func TestAdmitSubject_IssuerIDMustBeAtTheTierWritten(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	project := registerNamed(t, ctx, ti, "Claude Tag", anthropicIssuer, true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	_, err := admitUnder(t, ctx, ti, anthropicIssuer, &project, false, agentID)
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestAdmitSubject_IssuerIDMayNameTheInheritedOrganizationIssuer(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	organization := registerNamed(t, ctx, ti, "Claude Tag", anthropicIssuer, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	policy, err := admitUnder(t, ctx, ti, anthropicIssuer, &organization, true, agentID)
	require.NoError(t, err)
	require.Equal(t, organization, *policy.WorkloadIssuerID)
}

func TestAdmitSubject_IssuerIDRefusesAnInheritedIssuerAProjectRowNowOverrides(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	organization := registerNamed(t, ctx, ti, "Claude Tag", anthropicIssuer, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")
	// Registered after the caller chose the organization's issuer.
	registerNamed(t, ctx, ti, "Claude Tag project", anthropicIssuer, true)

	_, err := admitUnder(t, ctx, ti, anthropicIssuer, &organization, true, agentID)
	requireOopsCode(t, err, oops.CodeConflict)
	require.Contains(t, err.Error(), "takes precedence")

	require.Zero(t, liveAdmissions(t, ctx, ti, organization, workloadidentity.MatchKindExact, channelOne))
	require.Empty(t, liveAssignments(t, ctx, ti, agentID))
}

func TestAdmitSubject_IssuerIDRefusesAStoredURLTheIssClaimWouldMiss(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	// Hosts are case-insensitive, but the verification path matches the
	// stored column against spellings of the presented iss, never folding it.
	shouted := registerNamed(t, ctx, ti, "Claude Tag", "https://IDENTITY.ANTHROPIC.COM", true)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	_, err := admitUnder(t, ctx, ti, anthropicIssuer, &shouted, true, agentID)
	requireOopsCode(t, err, oops.CodeInvalid)
	require.Contains(t, err.Error(), "https://IDENTITY.ANTHROPIC.COM")

	// Lookup finds a trailing-slash spelling, but verification compares iss
	// with the stored URL exactly, so a rule under it could never sign in.
	slashed := registerNamed(t, ctx, ti, "Claude Tag slash", anthropicIssuer+"/", false)
	_, err = admitUnder(t, ctx, ti, anthropicIssuer, &slashed, false, agentID)
	requireOopsCode(t, err, oops.CodeInvalid)
	require.Contains(t, err.Error(), "verified against the stored URL exactly")

	exact := registerNamed(t, ctx, ti, "Claude Tag exact", anthropicIssuer, true)
	policy, err := admitUnder(t, ctx, ti, anthropicIssuer, &exact, true, agentID)
	require.NoError(t, err)
	require.Equal(t, exact, *policy.WorkloadIssuerID)
}

func TestAdmitSubject_IssuerIDOfAnotherOrganizationIsNotFound(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestService(t)

	registerNamed(t, ctx, ti, "Claude Tag", anthropicIssuer, false)
	agentID := newAgent(t, ctx, ti, "claude-tag-poc")

	unknown := uuid.NewString()
	_, err := admitUnder(t, ctx, ti, anthropicIssuer, &unknown, false, agentID)
	requireOopsCode(t, err, oops.CodeNotFound)
}
