package assistants

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/auth/assistanttokens"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestMCPAuthCallbackOAuthAuthorityDisabled(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"before_grant", "during_grant", "before_grant_restored", "during_grant_restored", "legacy_unbound"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			conn, err := assistantsInfra.CloneTestDatabase(t, "oauth_authority_"+phase)
			require.NoError(t, err)
			projectID, assistantID, _, threadID := insertAssistantFixture(t, conn)
			originEventID, originTriggerID := seedMCPAuthOrigin(t, conn, projectID, assistantID, threadID)
			seedAssistantOrgMetadata(t, conn)
			initialEvent, err := assistantrepo.New(conn).GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{AssistantThreadID: threadID, ProjectID: projectID})
			require.NoError(t, err)
			service := newCIMDAuthTestService(t, conn)
			service.core.assistantTokens = assistanttokens.New("test-secret", conn, nil, nil, nil)
			signaler := &stubWorkflowSignaler{signalledThreads: nil}
			service.signaler = signaler
			recoveryCore := newProvisioningCore(t, conn)
			suspend := func(ctx context.Context) error {
				if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
					if err := testrepo.New(tx).DisableDelegationOrganizationFixture(ctx, "org-test"); err != nil {
						return fmt.Errorf("disable OAuth test organization: %w", err)
					}
					if !strings.HasSuffix(phase, "_restored") {
						return nil
					}
					if _, err := adminrepo.New(tx).SuspendOrganizationTriggers(ctx, "org-test"); err != nil {
						return fmt.Errorf("suspend OAuth test triggers: %w", err)
					}
					if err := assistantrepo.New(tx).RestoreAssistantTriggerOrganizationFixture(ctx, "org-test"); err != nil {
						return fmt.Errorf("restore OAuth test organization: %w", err)
					}
					return recoveryCore.ensureDashboardTrigger(ctx, tx, "org-test", projectID, assistantID, "Restored assistant", true)
				}); err != nil {
					return fmt.Errorf("cycle OAuth test organization access: %w", err)
				}
				return nil
			}
			var exchanges atomic.Int32
			disableErrors := make(chan error, 1)
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				exchanges.Add(1)
				if strings.HasPrefix(phase, "during_grant") {
					disableErrors <- suspend(r.Context())
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"access_token":"test-token"}`))
			}))
			t.Cleanup(provider.Close)
			verifier, err := service.core.encryptionClient.Encrypt([]byte("test-verifier"))
			require.NoError(t, err)
			if phase == "legacy_unbound" {
				originEventID, originTriggerID = uuid.Nil, uuid.Nil
			}
			state, err := service.core.assistantTokens.GenerateMCPAuthFlow(assistanttokens.MCPAuthFlowInput{
				OriginEventID: originEventID, OriginTriggerID: originTriggerID,
				ProjectID: projectID, AssistantID: assistantID, ThreadID: threadID,
				FlowID: "flow", AttemptID: uuid.NewString(), UserID: "test-user",
				McpURL: "https://example.test/mcp/example", TTL: time.Minute,
				CodeVerifier: verifier, TokenEndpoint: provider.URL, ClientID: "test-client",
				RedirectURI: "https://example.test/rpc/assistantMcpAuth/flow/oauth/callback",
			})
			require.NoError(t, err)
			if strings.HasPrefix(phase, "before_grant") {
				require.NoError(t, suspend(t.Context()))
			}
			mux := goahttp.NewMuxer()
			Attach(mux, service)
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/rpc/assistantMcpAuth/flow/oauth/callback?code=test-code&state="+url.QueryEscape(state), nil).WithContext(ctx))
			require.Equal(t, http.StatusBadRequest, response.Code)
			require.Contains(t, response.Body.String(), "start a new connection")
			require.NotContains(t, response.Body.String(), "Authentication complete")
			if !strings.HasPrefix(phase, "during_grant") {
				require.EqualValues(t, 0, exchanges.Load())
			} else {
				require.EqualValues(t, 1, exchanges.Load())
				require.NoError(t, <-disableErrors)
			}
			latestEvent, err := assistantrepo.New(conn).GetLatestAssistantThreadEventByThreadID(t.Context(), assistantrepo.GetLatestAssistantThreadEventByThreadIDParams{AssistantThreadID: threadID, ProjectID: projectID})
			require.NoError(t, err)
			require.Equal(t, initialEvent.ID, latestEvent.ID)
			require.Empty(t, signaler.signalledThreads)
		})
	}
}
