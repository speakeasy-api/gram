package risk_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/risk"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk"
	riskrepo "github.com/speakeasy-api/gram/server/internal/risk/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestRiskSensitiveContentAccess(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"ordinary", "validated_support", "workos_impersonation", "demo_support", "demo_workos_impersonation"} {
		t.Run(session, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestRiskService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)
			projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID
			allowed := session == "ordinary" || session == "demo_support" || session == "demo_workos_impersonation"
			if session == "demo_support" || session == "demo_workos_impersonation" {
				orgID = constants.DemoOrganizationID
				require.NoError(t, testrepo.New(ti.conn).CreateOrganizationMetadataFixture(ctx, testrepo.CreateOrganizationMetadataFixtureParams{
					ID: orgID, Name: "Demo fixture", Slug: "demo-sensitive-content", GramAccountType: "enterprise",
					FreeTrialStartedAt: pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
					FreeTrialEndsAt:    pgtype.Timestamptz{Time: time.Now().UTC().Add(24 * time.Hour), Valid: true},
				}))
				project, err := projectsrepo.New(ti.conn).CreateProject(ctx, projectsrepo.CreateProjectParams{
					OrganizationID: orgID, Name: "Demo fixture", Slug: "demo-sensitive-content",
				})
				require.NoError(t, err)
				projectID = project.ID
				demoAuth := *authCtx
				demoAuth.ActiveOrganizationID = orgID
				demoAuth.ProjectID = &projectID
				authCtx = &demoAuth
				ctx = contextvalues.SetAuthContext(ctx, authCtx)
			}
			// These are real stored and loaded grants, so a denial cannot be an RBAC failure.
			ctx = withExactAccessGrants(t, ctx, ti.conn,
				authz.NewGrant(authz.ScopeOrgAdmin, orgID),
				authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
			)
			copied := *authCtx
			switch session {
			case "validated_support", "demo_support":
				copied.IsAdmin = true
				copied.SupportOrganizationID = orgID
				ctx = contextvalues.WithValidatedSupportSession(ctx, &copied)
				require.True(t, contextvalues.IsSupportSession(ctx))
			case "workos_impersonation", "demo_workos_impersonation":
				ctx = contextvalues.WithValidatedGramSession(ctx, &copied, true)
				require.True(t, contextvalues.IsLegacyImpersonatedSession(ctx))
			}

			secret := "raw credential"
			repo := riskrepo.New(ti.conn)
			chatID, err := repo.CreateChatForTest(ctx, riskrepo.CreateChatForTestParams{
				ProjectID: projectID, OrganizationID: orgID, UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{},
			})
			require.NoError(t, err)
			msgID, err := repo.CreateChatMessageForTest(ctx, riskrepo.CreateChatMessageForTestParams{
				ChatID: chatID, ProjectID: uuid.NullUUID{UUID: projectID, Valid: true}, Content: secret,
				UserID: pgtype.Text{}, ExternalUserID: pgtype.Text{},
			})
			require.NoError(t, err)
			chatRow := insertUnmaskFinding(t, ti, unmaskFinding{
				orgID: orgID, projectID: projectID.String(), chatID: chatID.String(), chatMessageID: msgID.String(),
				surface: "content", startPos: 0, endPos: int32(len(secret)), matchLen: uint32(len(secret)), matchRedacted: "<redacted>",
			})
			executionID := uuid.NewString()
			payload := `{"token":"raw credential"}`
			mcpRow := insertUnmaskFinding(t, ti, unmaskFinding{
				orgID: orgID, projectID: projectID.String(), chatID: uuid.NewString(),
				mediationSurface: "hosted_mcp", executionID: executionID, phase: "request",
				startPos: 10, endPos: int32(10 + len(secret)), matchLen: uint32(len(secret)), matchRedacted: "<redacted>",
			})
			require.NoError(t, ti.findingEvidence.Store(ctx, risk.MCPFindingEvidenceBatch{
				OrganizationID: orgID, ProjectID: projectID, CreatedAt: time.Now().UTC(),
				Findings:  []risk.MCPFindingEvidence{{ID: mcpRow, Match: secret}},
				Execution: &risk.MCPExecutionPayload{ExecutionID: executionID, Phase: "request", Payload: payload},
			}))

			for _, surface := range []string{"chat_match", "mcp_match", "full_payload"} {
				t.Run(surface, func(t *testing.T) {
					action := audit.ActionRiskResultUnmask
					if surface == "full_payload" {
						action = audit.ActionRiskResultRevealPayload
					}
					before, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, action)
					require.NoError(t, err)
					if surface == "full_payload" {
						res, err := ti.service.RevealRiskResultPayload(ctx, &gen.RevealRiskResultPayloadPayload{ID: mcpRow.String()})
						if allowed {
							require.NoError(t, err)
							require.Equal(t, "available", res.RevealState)
							require.Equal(t, payload, res.Payload)
						} else {
							var forbidden *oops.ShareableError
							require.ErrorAs(t, err, &forbidden)
							require.Equal(t, oops.CodeForbidden, forbidden.Code)
							require.Nil(t, res)
						}
					} else {
						id := chatRow
						if surface == "mcp_match" {
							id = mcpRow
						}
						res, err := ti.service.UnmaskRiskResult(ctx, &gen.UnmaskRiskResultPayload{ID: id.String()})
						if allowed {
							require.NoError(t, err)
							require.Equal(t, "available", res.RevealState)
							require.Equal(t, secret, res.Match)
						} else {
							var forbidden *oops.ShareableError
							require.ErrorAs(t, err, &forbidden)
							require.Equal(t, oops.CodeForbidden, forbidden.Code)
							require.Nil(t, res)
						}
					}
					after, err := audittest.AuditLogCountByAction(t.Context(), ti.conn, action)
					require.NoError(t, err)
					if allowed {
						require.Equal(t, before+1, after)
					} else {
						require.Equal(t, before, after, "denied reveals must not emit success audits")
					}
				})
			}
		})
	}
}

func TestRiskListingSessionTitles(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID
	ctx = withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, orgID),
		authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
	)
	policyID := seedUnmaskPolicy(t, ti, projectID, orgID, true)
	chatID, msgID := seedChatWithUser(t, ti, projectID, orgID, "")
	insertUnmaskFinding(t, ti, unmaskFinding{
		orgID: orgID, projectID: projectID.String(), chatID: chatID.String(), chatMessageID: msgID.String(),
		riskPolicyID: policyID.String(), matchLen: 12, matchRedacted: "<redacted>",
	})
	for _, session := range []string{"ordinary", "support", "workos"} {
		t.Run(session, func(t *testing.T) {
			t.Parallel()
			sessionCtx := ctx
			copied := *authCtx
			switch session {
			case "support":
				copied.IsAdmin = true
				copied.SupportOrganizationID = orgID
				sessionCtx = contextvalues.WithValidatedSupportSession(ctx, &copied)
			case "workos":
				sessionCtx = contextvalues.WithValidatedGramSession(ctx, &copied, true)
			}
			for _, filterChat := range []bool{false, true} {
				var chatFilter *string
				if filterChat {
					id := chatID.String()
					chatFilter = &id
				}
				results, err := ti.service.ListRiskResults(sessionCtx, &gen.ListRiskResultsPayload{ChatID: chatFilter})
				require.NoError(t, err)
				require.Len(t, results.Results, 1)
				if session == "ordinary" {
					require.Equal(t, new(false), results.Results[0].ContentWithheld)
					require.NotNil(t, results.Results[0].ChatTitle)
					require.Equal(t, "test chat", *results.Results[0].ChatTitle)
				} else {
					require.Equal(t, new(true), results.Results[0].ContentWithheld)
					require.Nil(t, results.Results[0].Match, "chat:read must not bypass impersonation protection")
					require.Empty(t, results.Results[0].Spans)
					require.Nil(t, results.Results[0].MatchRedacted)
					require.Nil(t, results.Results[0].Description)
					require.Nil(t, results.Results[0].ChatTitle)
				}
				agentResults, err := ti.service.ListRiskResultsForAgent(sessionCtx, &gen.ListRiskResultsForAgentPayload{ChatID: chatFilter})
				require.NoError(t, err)
				require.Len(t, agentResults.Results, 1)
				if session == "ordinary" {
					require.Equal(t, new(false), agentResults.Results[0].ContentWithheld)
					require.NotNil(t, agentResults.Results[0].ChatTitle)
					require.Equal(t, "test chat", *agentResults.Results[0].ChatTitle)
				} else {
					require.Equal(t, new(true), agentResults.Results[0].ContentWithheld)
					require.Empty(t, agentResults.Results[0].MatchRedacted)
					require.Nil(t, agentResults.Results[0].Description)
					require.Nil(t, agentResults.Results[0].ChatTitle)
				}
			}
			chats, err := ti.service.ListRiskResultsByChat(sessionCtx, &gen.ListRiskResultsByChatPayload{})
			require.NoError(t, err)
			require.Len(t, chats.Chats, 1)
			require.Equal(t, chatID.String(), chats.Chats[0].ChatID)
			if session == "ordinary" {
				require.Equal(t, new(false), chats.Chats[0].ContentWithheld)
				require.NotNil(t, chats.Chats[0].ChatTitle)
				require.Equal(t, "test chat", *chats.Chats[0].ChatTitle)
			} else {
				require.Equal(t, new(true), chats.Chats[0].ContentWithheld)
				require.Nil(t, chats.Chats[0].ChatTitle)
			}
		})
	}
}

// The dismissed listing redacts chat titles for an impersonated session, as
// the live listings do.
func TestRiskDismissedListingSessionTitles(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestRiskService(t)
	authCtx, _ := contextvalues.GetAuthContext(ctx)
	projectID, orgID := *authCtx.ProjectID, authCtx.ActiveOrganizationID
	ctx = withExactAccessGrants(t, ctx, ti.conn,
		authz.NewGrant(authz.ScopeOrgAdmin, orgID),
		authz.NewGrant(authz.ScopeChatRead, authz.WildcardResource),
	)
	policyID := seedUnmaskPolicy(t, ti, projectID, orgID, true)
	chatID, msgID := seedChatWithUser(t, ti, projectID, orgID, "")
	dismissedAt := time.Now().UTC()
	insertUnmaskFinding(t, ti, unmaskFinding{
		orgID: orgID, projectID: projectID.String(), chatID: chatID.String(), chatMessageID: msgID.String(),
		riskPolicyID: policyID.String(), matchLen: 12, matchRedacted: "<redacted>", falsePositiveAt: &dismissedAt,
	})

	dismissed, err := ti.service.ListDismissedRiskResults(ctx, &gen.ListDismissedRiskResultsPayload{})
	require.NoError(t, err)
	require.Len(t, dismissed.Results, 1)
	require.Equal(t, new(false), dismissed.Results[0].ContentWithheld)
	require.NotNil(t, dismissed.Results[0].ChatTitle)
	require.Equal(t, "test chat", *dismissed.Results[0].ChatTitle)

	copied := *authCtx
	copied.IsAdmin = true
	copied.SupportOrganizationID = orgID
	dismissed, err = ti.service.ListDismissedRiskResults(contextvalues.WithValidatedSupportSession(ctx, &copied), &gen.ListDismissedRiskResultsPayload{})
	require.NoError(t, err)
	require.Len(t, dismissed.Results, 1)
	require.Equal(t, new(true), dismissed.Results[0].ContentWithheld)
	require.Nil(t, dismissed.Results[0].ChatTitle)
	require.Nil(t, dismissed.Results[0].MatchRedacted)
	require.Nil(t, dismissed.Results[0].Description)
}
