package assistantmemories

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/assistant_memories"
	srv "github.com/speakeasy-api/gram/server/gen/http/assistant_memories/server"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/memory/repo"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// grantedService authenticates every request as the harness caller with a
// fixed set of grants, so the HTTP stack runs the real handlers and error
// mapping without a session store.
type grantedService struct {
	*Service
	authCtx *contextvalues.AuthContext
	grants  []authz.Grant
}

func (s grantedService) APIKeyAuth(ctx context.Context, _ string, _ *security.APIKeyScheme) (context.Context, error) {
	return authz.GrantsToContext(contextvalues.SetAuthContext(ctx, s.authCtx), s.grants), nil
}

type httpResponse struct {
	status int
	header http.Header
	body   map[string]any
}

func serveMemoryRequest(t *testing.T, svc gen.Service, method, path string) httpResponse {
	t.Helper()

	mux := goahttp.NewMuxer()
	endpoints := gen.NewEndpoints(svc)
	endpoints.Use(middleware.MapErrors())
	srv.Mount(mux, srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil))
	handler := middleware.DenialHeaders()(mux)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), method, path, nil))

	// The error id is random per response, so it is left out of the comparison.
	var body map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	delete(body, "id")

	return httpResponse{status: rec.Code, header: rec.Header(), body: body}
}

func TestAssistantMemories_HTTPDeniedLookupMatchesMissingMemory(t *testing.T) {
	t.Parallel()

	assistantA := uuid.New()
	assistantB := uuid.New()
	memoryB := uuid.New()
	missing := uuid.New()
	createdAt := time.Date(2026, 5, 5, 12, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		grants     func(projectID uuid.UUID) []authz.Grant
		wantStatus int
	}{
		{
			name: "no project-wide grant and a block on the owning assistant",
			grants: func(uuid.UUID) []authz.Grant {
				return []authz.Grant{
					authz.NewGrant(authz.ScopeAssistantWrite, assistantA.String()),
					authz.NewGrant(authz.ScopeAssistantBlockedRead, assistantB.String()),
					authz.NewGrant(authz.ScopeAssistantBlockedWrite, assistantB.String()),
				}
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "grant and a block on the owning assistant",
			grants: func(uuid.UUID) []authz.Grant {
				return []authz.Grant{
					authz.NewGrant(authz.ScopeAssistantWrite, assistantB.String()),
					authz.NewGrant(authz.ScopeAssistantBlockedRead, assistantB.String()),
					authz.NewGrant(authz.ScopeAssistantBlockedWrite, assistantB.String()),
				}
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "no grant on the owning assistant",
			grants: func(uuid.UUID) []authz.Grant {
				return []authz.Grant{
					authz.NewGrant(authz.ScopeAssistantWrite, assistantA.String()),
				}
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "project-wide grant blocked on the project",
			grants: func(projectID uuid.UUID) []authz.Grant {
				return []authz.Grant{
					authz.NewGrant(authz.ScopeAssistantWrite, projectID.String()),
					authz.NewGrant(authz.ScopeAssistantBlockedRead, projectID.String()),
					authz.NewGrant(authz.ScopeAssistantBlockedWrite, projectID.String()),
				}
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "project-wide grant and a block on the owning assistant",
			grants: func(projectID uuid.UUID) []authz.Grant {
				return []authz.Grant{
					authz.NewGrantWithSelector(authz.ScopeAssistantWrite, authz.Selector{
						authz.SelectorKeyResourceKind: authz.ResourceKindAssistant,
						authz.SelectorKeyResourceID:   authz.WildcardResource,
						authz.SelectorKeyProjectID:    projectID.String(),
					}),
					authz.NewGrant(authz.ScopeAssistantBlockedRead, assistantB.String()),
					authz.NewGrant(authz.ScopeAssistantBlockedWrite, assistantB.String()),
				}
			},
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			h, baseCtx := newTestHarness(t)
			deleted := false
			h.mem.getFn = func(_ context.Context, projectID, id uuid.UUID) (repo.GetAssistantMemoryByIDRow, error) {
				if id == memoryB {
					return repo.GetAssistantMemoryByIDRow(makeRepoMemory(memoryB, assistantB, projectID, createdAt)), nil
				}
				return repo.GetAssistantMemoryByIDRow{}, oops.E(oops.CodeNotFound, nil, "memory not found")
			}
			h.mem.deleteFn = func(context.Context, uuid.UUID, uuid.UUID) error {
				deleted = true
				return nil
			}

			authCtx, ok := contextvalues.GetAuthContext(baseCtx)
			require.True(t, ok)
			svc := grantedService{
				Service: h.svc,
				authCtx: authCtx,
				grants:  tt.grants(h.projectID),
			}

			for _, req := range []struct {
				method string
				path   string
			}{
				{method: http.MethodGet, path: srv.GetAssistantMemoryAssistantMemoriesPath()},
				{method: http.MethodDelete, path: srv.DeleteAssistantMemoryAssistantMemoriesPath()},
			} {
				denied := serveMemoryRequest(t, svc, req.method, req.path+"?id="+memoryB.String())
				absent := serveMemoryRequest(t, svc, req.method, req.path+"?id="+missing.String())

				require.Equal(t, tt.wantStatus, absent.status, "%s missing memory status", req.method)
				require.Equal(t, absent.status, denied.status, "%s status", req.method)
				require.Equal(t, absent.header.Get(middleware.HeaderRequiredScope), denied.header.Get(middleware.HeaderRequiredScope), "%s required scope header", req.method)
				require.Equal(t, absent.header.Get(middleware.HeaderRequiredResourceKind), denied.header.Get(middleware.HeaderRequiredResourceKind), "%s required resource kind header", req.method)
				require.Equal(t, absent.header, denied.header, "%s headers", req.method)
				require.Equal(t, absent.body, denied.body, "%s body", req.method)
			}
			require.False(t, deleted, "a denied delete must not reach the memory store")
		})
	}
}
