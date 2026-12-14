package agent_test

import (
	"context"
	"fmt"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	gen "github.com/speakeasy-api/gram/server/gen/agent"
	"github.com/speakeasy-api/gram/server/internal/agent/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// stubClaudePlugins records the member and project each render was for.
type stubClaudePlugins struct {
	userID    string
	projectID uuid.UUID
	orgSlug   string
}

func (s *stubClaudePlugins) ClaudeWebObservabilityPlugin(_ context.Context, _, orgSlug string, projectID uuid.UUID, _, userID string) ([]byte, error) {
	s.userID, s.projectID, s.orgSlug = userID, projectID, orgSlug
	return []byte("zip"), nil
}

func TestGetClaudeObservabilityPlugin_RendersForKeyOwner(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
	stub := &stubClaudePlugins{}
	ti.service.WithClaudeObservabilityPlugins(stub)
	ctx = withPerUserKeyAuth(t, ctx, mockidp.MockUserEmail)

	res, body, err := ti.service.GetClaudeObservabilityPlugin(ctx, &gen.GetClaudeObservabilityPluginPayload{})
	require.NoError(t, err)
	data, err := io.ReadAll(body)
	require.NoError(t, err)

	require.Equal(t, "zip", string(data))
	require.Equal(t, "application/zip", res.ContentType)
	require.Equal(t, mockidp.MockOrgSlug, stub.orgSlug, "the archive is named for the org's real slug")
	require.Equal(t, `attachment; filename="`+mockidp.MockOrgSlug+`-observability-claude.zip"`, res.ContentDisposition)
	require.Equal(t, mockidp.MockUserID, stub.userID, "the key is minted for the key's owner")
	require.Equal(t, ti.projectID, stub.projectID)
}

// The org install key is shared by every device in the org, so it cannot
// prove which member is asking; accepting it would let any holder mint a key
// attributed to any member and revoke theirs.
func TestGetClaudeObservabilityPlugin_RefusesOrgInstallKey(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
	stub := &stubClaudePlugins{}
	ti.service.WithClaudeObservabilityPlugins(stub)

	_, _, err := ti.service.GetClaudeObservabilityPlugin(ctx, &gen.GetClaudeObservabilityPluginPayload{})
	requireCode(t, err, oops.CodeForbidden)
	require.Empty(t, stub.userID, "no key is minted for the org install key")
}

func TestGetClaudeObservabilityPlugin_RefusesNonMember(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
	stub := &stubClaudePlugins{}
	ti.service.WithClaudeObservabilityPlugins(stub)
	ctx = withPerUserKeyAuth(t, ctx, "stranger@example.com")

	_, _, err := ti.service.GetClaudeObservabilityPlugin(ctx, &gen.GetClaudeObservabilityPluginPayload{})
	requireCode(t, err, oops.CodeForbidden)
	require.Empty(t, stub.userID, "no key is minted for a non-member")
}

func TestGetClaudeObservabilityPlugin_RefusesAgentIdentity(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
	stub := &stubClaudePlugins{}
	ti.service.WithClaudeObservabilityPlugins(stub)
	agentCtx, _ := withAgentKeyAuth(t, ctx, ti, "CI agent")

	_, _, err := ti.service.GetClaudeObservabilityPlugin(agentCtx, &gen.GetClaudeObservabilityPluginPayload{})
	requireCode(t, err, oops.CodeForbidden)
	require.Empty(t, stub.userID, "no key is minted for an agent identity")
}

func TestGetClaudeObservabilityPlugin_NotFoundWithoutObservabilityPlugin(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, ctx context.Context, ti *testInstance){
		"unpublished": func(t *testing.T, _ context.Context, _ *testInstance) {
			t.Helper()
		},
		"connection without a marketplace token": func(t *testing.T, ctx context.Context, ti *testInstance) {
			t.Helper()
			publishMarketplace(t, ctx, ti.conn, ti.projectID, "")
		},
		"disabled": func(t *testing.T, ctx context.Context, ti *testInstance) {
			t.Helper()
			publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
			disableObservability(t, ctx, ti.conn, ti.projectID)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestAgentService(t)
			setup(t, ctx, ti)
			stub := &stubClaudePlugins{}
			ti.service.WithClaudeObservabilityPlugins(stub)
			ctx = withPerUserKeyAuth(t, ctx, mockidp.MockUserEmail)

			_, _, err := ti.service.GetClaudeObservabilityPlugin(ctx, &gen.GetClaudeObservabilityPluginPayload{})
			requireCode(t, err, oops.CodeNotFound)
			require.Empty(t, stub.userID)
		})
	}
}

// The optional preflight cannot bypass the strict post-verification reread.
type verifyingClaudePlugins struct {
	stubClaudePlugins
	verify func(context.Context, string, uuid.UUID, []string) error
	calls  int
}

func (s *verifyingClaudePlugins) VerifyClaudeObservabilityDownload(ctx context.Context, orgID string, projectID uuid.UUID, principals []string) error {
	s.calls++
	return s.verify(ctx, orgID, projectID, principals)
}

func TestGetClaudeObservabilityPlugin_VerifiesBeforeStrictSelection(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"verified", "unproven", "read-error", "opted-out", "verified-absent"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestAgentService(t)
			publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
			q := repo.New(ti.conn)
			evidence := repo.SetPublishedHooksEvidenceFixtureParams{ProjectID: ti.projectID, McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{}`)}
			err := q.SetPublishedHooksEvidenceFixture(ctx, evidence)
			require.NoError(t, err)
			if state == "opted-out" {
				disableObservability(t, ctx, ti.conn, ti.projectID)
			}
			if state == "verified-absent" {
				evidence.HooksConfig = []byte(`{"hooks_verified_absent":true}`)
				err = q.SetPublishedHooksEvidenceFixture(ctx, evidence)
				require.NoError(t, err)
			}
			stub := &verifyingClaudePlugins{}
			stub.verify = func(ctx context.Context, _ string, projectID uuid.UUID, _ []string) error {
				require.Equal(t, ti.projectID, projectID)
				if state == "read-error" {
					return oops.E(oops.CodeFailedPrecondition, nil, "Retry verification")
				}
				if state == "verified" {
					evidence.HooksVersion = "legacy"
					if err := q.SetPublishedHooksEvidenceFixture(ctx, evidence); err != nil {
						return fmt.Errorf("set verified hooks evidence: %w", err)
					}
					return nil
				}
				return nil
			}
			ti.service.WithClaudeObservabilityPlugins(stub)
			ctx = withPerUserKeyAuth(t, ctx, mockidp.MockUserEmail)
			_, body, err := ti.service.GetClaudeObservabilityPlugin(ctx, &gen.GetClaudeObservabilityPluginPayload{})
			if state == "verified" {
				require.NoError(t, err)
				require.NotNil(t, body)
				require.Equal(t, mockidp.MockUserID, stub.userID)
			} else {
				require.Error(t, err)
				require.Nil(t, body)
				require.Empty(t, stub.userID, "no archive/key renderer without proof")
			}
			if state == "opted-out" || state == "verified-absent" {
				require.Zero(t, stub.calls)
			} else {
				require.Equal(t, 1, stub.calls)
			}
		})
	}
}

func TestGetClaudeObservabilityPlugin_UsesAlreadyVerifiedMarketplace(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "default-token")
	require.NoError(t, repo.New(ti.conn).SetPublishedHooksEvidenceFixture(ctx, repo.SetPublishedHooksEvidenceFixtureParams{ProjectID: ti.projectID, McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{}`)}))
	beta := seedProject(t, ctx, ti.conn, ti.orgID, "beta")
	publishMarketplace(t, ctx, ti.conn, beta, "beta-token")
	betaTool := seedPlugin(t, ctx, ti.conn, ti.orgID, beta, "beta-tool")
	assignPlugin(t, ctx, ti.conn, betaTool, ti.orgID, "*")
	stub := &verifyingClaudePlugins{}
	stub.verify = func(context.Context, string, uuid.UUID, []string) error {
		t.Fatal("an ambiguous earlier marketplace must not block an authorized verified package")
		return nil
	}
	ti.service.WithClaudeObservabilityPlugins(stub)
	ctx = withPerUserKeyAuth(t, ctx, mockidp.MockUserEmail)
	_, body, err := ti.service.GetClaudeObservabilityPlugin(ctx, &gen.GetClaudeObservabilityPluginPayload{})
	require.NoError(t, err)
	require.NotNil(t, body)
	require.Equal(t, beta, stub.projectID)
	require.Zero(t, stub.calls)
}

func TestGetClaudeObservabilityPlugin_TriesLaterAmbiguousMarketplace(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"read-error", "absent", "unproven", "all-fail", "unassigned", "revoked"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestAgentService(t)
			q := repo.New(ti.conn)
			publishMarketplace(t, ctx, ti.conn, ti.projectID, "default-token")
			firstEvidence := repo.SetPublishedHooksEvidenceFixtureParams{ProjectID: ti.projectID, McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{}`)}
			require.NoError(t, q.SetPublishedHooksEvidenceFixture(ctx, firstEvidence))
			beta := seedProject(t, ctx, ti.conn, ti.orgID, "beta")
			publishMarketplace(t, ctx, ti.conn, beta, "beta-token")
			betaEvidence := repo.SetPublishedHooksEvidenceFixtureParams{ProjectID: beta, McpFingerprints: []byte(`{}`), HooksConfig: []byte(`{}`)}
			require.NoError(t, q.SetPublishedHooksEvidenceFixture(ctx, betaEvidence))
			betaTool := seedPlugin(t, ctx, ti.conn, ti.orgID, beta, "beta-tool")
			if state != "unassigned" {
				assignPlugin(t, ctx, ti.conn, betaTool, ti.orgID, "*")
			}
			var attempted []uuid.UUID
			stub := &verifyingClaudePlugins{}
			stub.verify = func(ctx context.Context, orgID string, projectID uuid.UUID, principals []string) error {
				require.Equal(t, ti.orgID, orgID)
				require.NotEmpty(t, principals)
				attempted = append(attempted, projectID)
				if projectID == ti.projectID {
					if state == "absent" {
						firstEvidence.HooksConfig = []byte(`{"hooks_verified_absent":true}`)
						require.NoError(t, q.SetPublishedHooksEvidenceFixture(ctx, firstEvidence))
					}
					if state == "revoked" {
						disableObservability(t, ctx, ti.conn, beta)
					}
					if state == "unproven" {
						return nil // A successful preflight is not publication proof.
					}
					return oops.E(oops.CodeFailedPrecondition, nil, "Retry verification")
				}
				require.Equal(t, beta, projectID)
				if state == "all-fail" {
					return oops.E(oops.CodeFailedPrecondition, nil, "Later verification failed")
				}
				betaEvidence.HooksVersion = "legacy"
				return q.SetPublishedHooksEvidenceFixture(ctx, betaEvidence)
			}
			ti.service.WithClaudeObservabilityPlugins(stub)
			ctx = withPerUserKeyAuth(t, ctx, mockidp.MockUserEmail)
			_, body, err := ti.service.GetClaudeObservabilityPlugin(ctx, &gen.GetClaudeObservabilityPluginPayload{})
			if state == "all-fail" || state == "unassigned" || state == "revoked" {
				requireCode(t, err, oops.CodeFailedPrecondition)
				require.ErrorContains(t, err, "Retry verification")
				require.Nil(t, body)
				require.Empty(t, stub.userID, "failure must not mint a key or render")
			} else {
				require.NoError(t, err)
				require.NotNil(t, body)
				require.NoError(t, body.Close())
				require.Equal(t, beta, stub.projectID)
			}
			if state == "unassigned" || state == "revoked" {
				require.Equal(t, []uuid.UUID{ti.projectID}, attempted)
			} else {
				require.Equal(t, []uuid.UUID{ti.projectID, beta}, attempted)
			}
		})
	}
}
