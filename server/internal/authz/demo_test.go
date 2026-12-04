package authz_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
)

func TestIsDemoOrganization(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		buildCtx func(ctx context.Context) context.Context
		want     bool
	}{
		{
			name:     "empty context",
			buildCtx: func(ctx context.Context) context.Context { return ctx },
			want:     false,
		},
		{
			name: "ordinary organization",
			buildCtx: func(ctx context.Context) context.Context {
				return contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
					ActiveOrganizationID: "org_fixture",
					UserID:               "user_fixture",
				})
			},
			want: false,
		},
		{
			name: "demo organization session",
			buildCtx: func(ctx context.Context) context.Context {
				return contextvalues.SetAuthContext(ctx, &contextvalues.AuthContext{
					ActiveOrganizationID: constants.DemoOrganizationID,
					UserID:               "user_visitor",
				})
			},
			want: true,
		},
		{
			name: "support session in demo organization",
			buildCtx: func(ctx context.Context) context.Context {
				return contextvalues.WithValidatedSupportSession(ctx, &contextvalues.AuthContext{
					ActiveOrganizationID:  constants.DemoOrganizationID,
					UserID:                "user_admin",
					IsAdmin:               true,
					SupportOrganizationID: constants.DemoOrganizationID,
				})
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, authz.IsDemoOrganization(tc.buildCtx(t.Context())))
		})
	}
}
