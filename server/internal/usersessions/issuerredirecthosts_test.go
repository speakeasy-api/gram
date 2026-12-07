package usersessions_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	orggen "github.com/speakeasy-api/gram/server/gen/organization_user_session_issuers"
	"github.com/speakeasy-api/gram/server/gen/types"
	projectgen "github.com/speakeasy-api/gram/server/gen/user_session_issuers"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestUserSessionIssuerRedirectHosts(t *testing.T) {
	t.Parallel()
	for _, tier := range []string{"project", "organization"} {
		t.Run(tier, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestService(t)
			create := func(hosts []string) (*types.UserSessionIssuer, error) {
				if tier == "organization" {
					return ti.service.CreateIssuer(ctx, &orggen.CreateIssuerPayload{
						Slug: "redirect-policy", AuthnChallengeMode: "chain", SessionDurationHours: 24, AllowedRedirectHosts: hosts,
					})
				}
				return ti.service.CreateUserSessionIssuer(ctx, &projectgen.CreateUserSessionIssuerPayload{
					Slug: "redirect-policy", AuthnChallengeMode: "chain", SessionDurationHours: 24, AllowedRedirectHosts: hosts,
				})
			}
			update := func(id string, hosts []string) (*types.UserSessionIssuer, error) {
				if tier == "organization" {
					return ti.service.UpdateIssuer(ctx, &orggen.UpdateIssuerPayload{ID: id, AllowedRedirectHosts: hosts})
				}
				return ti.service.UpdateUserSessionIssuer(ctx, &projectgen.UpdateUserSessionIssuerPayload{ID: id, AllowedRedirectHosts: hosts})
			}
			get := func(id string) (*types.UserSessionIssuer, error) {
				if tier == "organization" {
					return ti.service.GetIssuer(ctx, &orggen.GetIssuerPayload{ID: id})
				}
				return ti.service.GetUserSessionIssuer(ctx, &projectgen.GetUserSessionIssuerPayload{ID: &id})
			}

			invalid := []string{"https://callback.example.com"}
			_, err := create(invalid)
			requireOopsCode(t, err, oops.CodeBadRequest)

			want := []string{"callback.example.com"}
			created, err := create([]string{"Callback.Example.COM", "callback.example.com"})
			require.NoError(t, err)
			require.Equal(t, want, created.AllowedRedirectHosts)

			if tier == "organization" {
				listed, err := ti.service.ListIssuers(ctx, &orggen.ListIssuersPayload{Tier: &tier})
				require.NoError(t, err)
				require.Len(t, listed.Items, 1)
				require.Equal(t, want, listed.Items[0].AllowedRedirectHosts)
			} else {
				listed, err := ti.service.ListUserSessionIssuers(ctx, &projectgen.ListUserSessionIssuersPayload{})
				require.NoError(t, err)
				require.Len(t, listed.Items, 1)
				require.Equal(t, want, listed.Items[0].AllowedRedirectHosts)
			}

			_, err = update(created.ID, invalid)
			requireOopsCode(t, err, oops.CodeBadRequest)
			preserved, err := update(created.ID, nil)
			require.NoError(t, err)
			require.Equal(t, want, preserved.AllowedRedirectHosts)

			replaced, err := update(created.ID, []string{"New.Example.COM"})
			require.NoError(t, err)
			require.Equal(t, []string{"new.example.com"}, replaced.AllowedRedirectHosts)
			loaded, err := get(created.ID)
			require.NoError(t, err)
			require.Equal(t, replaced.AllowedRedirectHosts, loaded.AllowedRedirectHosts)

			cleared, err := update(created.ID, []string{})
			require.NoError(t, err)
			require.Equal(t, []string{}, cleared.AllowedRedirectHosts)
			entry, err := audittest.LatestAuditLogByActionAndSubject(ctx, ti.conn, audit.ActionUserSessionIssuerUpdate, created.ID)
			require.NoError(t, err)
			before, err := audittest.DecodeAuditData(entry.BeforeSnapshot)
			require.NoError(t, err)
			after, err := audittest.DecodeAuditData(entry.AfterSnapshot)
			require.NoError(t, err)
			require.Equal(t, []any{"new.example.com"}, before["AllowedRedirectHosts"])
			require.Equal(t, []any{}, after["AllowedRedirectHosts"])
			loaded, err = get(created.ID)
			require.NoError(t, err)
			require.Equal(t, []string{}, loaded.AllowedRedirectHosts)
		})
	}
}
