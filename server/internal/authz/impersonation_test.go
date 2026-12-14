package authz_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestRefuseImpersonatedSession(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		buildCtx    func(ctx context.Context) context.Context
		wantCode    oops.Code
		wantContain string
	}{
		{
			name: "ordinary validated session allowed",
			buildCtx: func(ctx context.Context) context.Context {
				return contextvalues.WithValidatedGramSession(ctx, &contextvalues.AuthContext{
					ActiveOrganizationID: "org_fixture",
					UserID:               "user_fixture",
				}, false)
			},
		},
		{
			name: "empty context allowed",
			buildCtx: func(ctx context.Context) context.Context {
				return ctx
			},
		},
		{
			name: "support session on active organization refused",
			buildCtx: func(ctx context.Context) context.Context {
				authCtx := &contextvalues.AuthContext{
					ActiveOrganizationID:  "org_fixture",
					UserID:                "user_admin",
					IsAdmin:               true,
					SupportOrganizationID: "org_fixture",
				}
				return contextvalues.WithValidatedSupportSession(ctx, authCtx)
			},
			wantCode:    oops.CodeForbidden,
			wantContain: "API key creation is not available while impersonating an organization",
		},
		{
			name: "support session on demo organization refused",
			buildCtx: func(ctx context.Context) context.Context {
				authCtx := &contextvalues.AuthContext{
					ActiveOrganizationID:  constants.DemoOrganizationID,
					UserID:                "user_admin",
					IsAdmin:               true,
					SupportOrganizationID: constants.DemoOrganizationID,
				}
				return contextvalues.WithValidatedSupportSession(ctx, authCtx)
			},
			wantCode:    oops.CodeForbidden,
			wantContain: "API key creation is not available while impersonating an organization",
		},
		{
			name: "support session targeting another organization allowed",
			buildCtx: func(ctx context.Context) context.Context {
				authCtx := &contextvalues.AuthContext{
					ActiveOrganizationID:  "org_own",
					UserID:                "user_admin",
					IsAdmin:               true,
					SupportOrganizationID: "org_other",
				}
				return contextvalues.WithValidatedSupportSession(ctx, authCtx)
			},
		},
		{
			name: "non-admin with support organization id allowed",
			buildCtx: func(ctx context.Context) context.Context {
				authCtx := &contextvalues.AuthContext{
					ActiveOrganizationID:  "org_fixture",
					UserID:                "user_member",
					IsAdmin:               false,
					SupportOrganizationID: "org_fixture",
				}
				return contextvalues.WithValidatedSupportSession(ctx, authCtx)
			},
		},
		{
			name: "unvalidated support organization id allowed",
			buildCtx: func(ctx context.Context) context.Context {
				return contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
					ActiveOrganizationID:  "org_fixture",
					UserID:                "user_admin",
					IsAdmin:               true,
					SupportOrganizationID: "org_fixture",
				})
			},
		},
		{
			name: "legacy impersonated user session refused",
			buildCtx: func(ctx context.Context) context.Context {
				return contextvalues.WithValidatedGramSession(ctx, &contextvalues.AuthContext{
					ActiveOrganizationID: "org_fixture",
					UserID:               "user_fixture",
				}, true)
			},
			wantCode:    oops.CodeForbidden,
			wantContain: "API key creation is not available while impersonating a user",
		},
		{
			name: "support session takes precedence over legacy user impersonation",
			buildCtx: func(ctx context.Context) context.Context {
				authCtx := &contextvalues.AuthContext{
					ActiveOrganizationID:  "org_fixture",
					UserID:                "user_admin",
					IsAdmin:               true,
					SupportOrganizationID: "org_fixture",
				}
				ctx = contextvalues.WithValidatedGramSession(ctx, authCtx, true)
				validated, _ := contextvalues.GetAuthContext(ctx)
				return contextvalues.WithValidatedSupportSession(ctx, validated)
			},
			wantCode:    oops.CodeForbidden,
			wantContain: "API key creation is not available while impersonating an organization",
		},
		{
			name: "chat session from an impersonated session refused",
			buildCtx: func(ctx context.Context) context.Context {
				ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{ActiveOrganizationID: "org_fixture", UserID: "user_fixture"})
				return contextvalues.WithChatSessionProvenance(ctx, contextvalues.ChatSessionProvenanceImpersonated)
			},
			wantCode:    oops.CodeForbidden,
			wantContain: "API key creation is not available while impersonating a session",
		},
		{
			name: "chat session from an ordinary session allowed",
			buildCtx: func(ctx context.Context) context.Context {
				ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{ActiveOrganizationID: "org_fixture", UserID: "user_fixture"})
				return contextvalues.WithChatSessionProvenance(ctx, contextvalues.ChatSessionProvenanceOrdinary)
			},
		},
		{
			name: "chat session with unverified provenance allowed",
			buildCtx: func(ctx context.Context) context.Context {
				ctx = contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{ActiveOrganizationID: "org_fixture", UserID: "user_fixture"})
				return contextvalues.WithChatSessionProvenance(ctx, contextvalues.ChatSessionProvenanceUnverified)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := authz.RefuseImpersonatedSession(tt.buildCtx(t.Context()), "API key creation")
			if tt.wantCode == "" {
				require.NoError(t, err)
				return
			}
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, tt.wantCode, oopsErr.Code)
			require.ErrorContains(t, err, tt.wantContain)
		})
	}
}
