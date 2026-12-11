package skills_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestSkillShare_RefusesImpersonatedSessions(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "impersonated-share", "A skill shared while impersonating.")
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = authCtx.ActiveOrganizationID

	before, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillShareLinkCreate)
	require.NoError(t, err)

	supportCtx := contextvalues.WithValidatedSupportSession(ctx, &support)
	require.True(t, contextvalues.IsSupportSession(supportCtx))
	legacyCtx := contextvalues.WithValidatedGramSession(ctx, authCtx, true)
	_, err = ti.service.Share(supportCtx, &gen.SharePayload{SkillID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ti.service.Share(legacyCtx, &gen.SharePayload{SkillID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	requireOopsCode(t, err, oops.CodeForbidden)

	after, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionSkillShareLinkCreate)
	require.NoError(t, err)
	require.Equal(t, before, after, "a refused share creates no link")
}

func TestSkillReads_OmitShareTokenForImpersonatedSessions(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	created := createSkill(t, ctx, ti, "impersonated-read", "A shared skill read while impersonating.")
	link, err := ti.service.Share(ctx, &gen.SharePayload{SkillID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
	require.NoError(t, err)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	support := *authCtx
	support.IsAdmin = true
	support.SupportOrganizationID = authCtx.ActiveOrganizationID

	listedToken := func(t *testing.T, readCtx context.Context) *string {
		t.Helper()
		listed, err := ti.service.List(readCtx, &gen.ListPayload{Cursor: nil, Limit: 10, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
		require.NoError(t, err)
		for _, skill := range listed.Skills {
			if skill.ID == created.Skill.ID {
				return skill.ShareToken
			}
		}
		require.FailNow(t, "the shared skill is listed")
		return nil
	}
	detailToken := func(t *testing.T, readCtx context.Context) *string {
		t.Helper()
		got, err := ti.service.Get(readCtx, &gen.GetPayload{ID: created.Skill.ID, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil})
		require.NoError(t, err)
		return got.Skill.ShareToken
	}

	for name, readCtx := range map[string]context.Context{
		"support session":             contextvalues.WithValidatedSupportSession(ctx, &support),
		"legacy impersonated session": contextvalues.WithValidatedGramSession(ctx, authCtx, true),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Nil(t, detailToken(t, readCtx))
			require.Nil(t, listedToken(t, readCtx))
		})
	}

	t.Run("member", func(t *testing.T) {
		t.Parallel()
		require.Equal(t, link.Token, *detailToken(t, ctx))
		require.Equal(t, link.Token, *listedToken(t, ctx))
	})
}
