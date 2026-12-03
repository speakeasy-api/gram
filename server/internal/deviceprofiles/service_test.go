package deviceprofiles_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/device_profiles"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	"github.com/speakeasy-api/gram/server/internal/userblock"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

type testService struct {
	service *deviceprofiles.Service
	conn    *pgxpool.Pool
	email   string
}

func newTestService(t *testing.T) (context.Context, *testService) {
	t.Helper()

	ctx := t.Context()
	logger := testenv.NewLogger(t)
	tracerProvider := testenv.NewTracerProvider(t)

	conn, err := infra.CloneTestDatabase(t, "deviceprofiles_service")
	require.NoError(t, err)
	redisClient, err := infra.NewRedisClient(t, 0)
	require.NoError(t, err)

	billingClient := billing.NewStubClient(logger, tracerProvider)
	sessionManager := testenv.NewTestManager(t, logger, tracerProvider, conn, redisClient, cache.Suffix("gram-local"), billingClient)
	ctx = authztest.InitAuthContext(t, ctx, conn, sessionManager)
	authzEngine := authz.NewEngine(logger, conn, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, authCtx.Email)

	return ctx, &testService{
		service: deviceprofiles.NewService(logger, tracerProvider, conn, sessionManager, authzEngine, audit.NewLogger()),
		conn:    conn,
		email:   *authCtx.Email,
	}
}

func requireOopsCode(t *testing.T, err error, code oops.Code) {
	t.Helper()

	var oopsErr *oops.ShareableError
	require.ErrorAs(t, err, &oopsErr)
	require.Equal(t, code, oopsErr.Code)
}

func auditCount(t *testing.T, ctx context.Context, conn *pgxpool.Pool, action audit.Action) int64 {
	t.Helper()

	count, err := audittest.AuditLogCountByAction(ctx, conn, action)
	require.NoError(t, err)
	return count
}

func bedrockPayload(name string) *gen.CreateProfilePayload {
	return &gen.CreateProfilePayload{
		ApikeyToken:  nil,
		SessionToken: nil,
		Name:         name,
		Layer:        "user",
		Harnesses:    []string{"claude_code"},
		Configurations: []*gen.DeviceProfileConfiguration{{
			Type: "inference_endpoint",
			Body: map[string]any{"provider": "bedrock", "region": "us-east-1", "aws_profile": "dev"},
		}},
	}
}

func TestCreateGetAndListProfiles(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	before := auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileCreate)

	created, err := ts.service.CreateProfile(ctx, bedrockPayload("  Bedrock  "))
	require.NoError(t, err)
	require.Equal(t, "Bedrock", created.Name)
	require.Equal(t, "user", created.Layer)
	require.Equal(t, []string{"claude_code"}, created.Harnesses)
	require.Len(t, created.Configurations, 1)
	require.Equal(t, "us-east-1", created.Configurations[0].Body["region"])
	require.Equal(t, 0, created.RuleCount)
	require.Equal(t, before+1, auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileCreate))

	got, err := ts.service.GetProfile(ctx, &gen.GetProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: created.ID})
	require.NoError(t, err)
	require.Equal(t, created, got)

	listed, err := ts.service.ListProfiles(ctx, &gen.ListProfilesPayload{ApikeyToken: nil, SessionToken: nil})
	require.NoError(t, err)
	require.Len(t, listed.Profiles, 1)
	require.Equal(t, created.ID, listed.Profiles[0].ID)
}

func TestCreateProfileRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(p *gen.CreateProfilePayload)
	}{
		{name: "empty name", mutate: func(p *gen.CreateProfilePayload) { p.Name = " " }},
		{name: "unknown layer", mutate: func(p *gen.CreateProfilePayload) { p.Layer = "system" }},
		{name: "no harnesses", mutate: func(p *gen.CreateProfilePayload) { p.Harnesses = nil }},
		{name: "unsupported harness", mutate: func(p *gen.CreateProfilePayload) { p.Harnesses = []string{"codex"} }},
		{name: "invalid inference endpoint", mutate: func(p *gen.CreateProfilePayload) {
			p.Configurations[0].Body = map[string]any{"provider": "bedrock"}
		}},
		{name: "duplicate configuration type", mutate: func(p *gen.CreateProfilePayload) {
			p.Configurations = append(p.Configurations, p.Configurations[0])
		}},
		{name: "command key", mutate: func(p *gen.CreateProfilePayload) {
			p.Configurations = []*gen.DeviceProfileConfiguration{{Type: "hard_coded_config", Body: map[string]any{"apiKeyHelper": "/bin/key"}}}
		}},
		{name: "managed env not on the helper allow-list", mutate: func(p *gen.CreateProfilePayload) {
			p.Layer = "managed"
			p.Configurations = []*gen.DeviceProfileConfiguration{{Type: "hard_coded_config", Body: map[string]any{"env": map[string]any{"ENABLE_CLAUDEAI_MCP_SERVERS": "false"}}}}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ts := newTestService(t)
			payload := bedrockPayload("Profile")
			tc.mutate(payload)

			_, err := ts.service.CreateProfile(ctx, payload)
			requireOopsCode(t, err, oops.CodeBadRequest)
		})
	}
}

func TestCreateProfileRejectsDuplicateName(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	_, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)

	_, err = ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestUpdateProfileReplacesConfigurations(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	created, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)
	before := auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileUpdate)

	updated, err := ts.service.UpdateProfile(ctx, &gen.UpdateProfilePayload{
		ApikeyToken:  nil,
		SessionToken: nil,
		ID:           created.ID,
		Name:         "Locked down",
		Layer:        "managed",
		Harnesses:    []string{"claude_code"},
		Configurations: []*gen.DeviceProfileConfiguration{{
			Type: "hard_coded_config",
			Body: map[string]any{"permissions": map[string]any{"disableBypassPermissionsMode": "disable"}},
		}},
	})
	require.NoError(t, err)
	require.Equal(t, "Locked down", updated.Name)
	require.Equal(t, "managed", updated.Layer)
	require.Len(t, updated.Configurations, 1)
	require.Equal(t, "hard_coded_config", updated.Configurations[0].Type)
	require.Equal(t, before+1, auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileUpdate))

	record, err := audittest.LatestAuditLogByAction(ctx, ts.conn, audit.ActionDeviceProfileUpdate)
	require.NoError(t, err)
	beforeSnapshot, err := audittest.DecodeAuditData(record.BeforeSnapshot)
	require.NoError(t, err)
	require.Equal(t, "Bedrock", beforeSnapshot["name"])
	afterSnapshot, err := audittest.DecodeAuditData(record.AfterSnapshot)
	require.NoError(t, err)
	require.Equal(t, "Locked down", afterSnapshot["name"])
}

func TestUpdateProfileNotFound(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	payload := bedrockPayload("Bedrock")
	_, err := ts.service.UpdateProfile(ctx, &gen.UpdateProfilePayload{
		ApikeyToken:    nil,
		SessionToken:   nil,
		ID:             "0193f0a0-0000-7000-8000-000000000000",
		Name:           payload.Name,
		Layer:          payload.Layer,
		Harnesses:      payload.Harnesses,
		Configurations: payload.Configurations,
	})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestDeleteProfileRefusedWhileARuleUsesIt(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	created, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)
	_, err = ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: created.ID},
	}})
	require.NoError(t, err)

	err = ts.service.DeleteProfile(ctx, &gen.DeleteProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: created.ID})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{}})
	require.NoError(t, err)
	before := auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileDelete)

	err = ts.service.DeleteProfile(ctx, &gen.DeleteProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: created.ID})
	require.NoError(t, err)
	require.Equal(t, before+1, auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileDelete))

	_, err = ts.service.GetProfile(ctx, &gen.GetProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: created.ID})
	requireOopsCode(t, err, oops.CodeNotFound)
}

func TestReplaceRulesOrdersAndWarns(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	base, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)
	shadowed, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock copy"))
	require.NoError(t, err)
	before := auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileRulesReplace)

	result, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: base.ID},
		{PrincipalUrn: "email:" + ts.email, ProfileID: shadowed.ID},
	}})
	require.NoError(t, err)
	require.Len(t, result.Rules, 2)
	require.Equal(t, 0, result.Rules[0].Position)
	require.Equal(t, "*", result.Rules[0].PrincipalUrn)
	require.Equal(t, "Bedrock copy", result.Rules[1].ProfileName)
	require.Len(t, result.Warnings, 1)
	require.Equal(t, "rule_contributes_nothing", result.Warnings[0].Kind)
	require.Equal(t, result.Rules[1].ID, result.Warnings[0].RuleID)
	require.Equal(t, before+1, auditCount(t, ctx, ts.conn, audit.ActionDeviceProfileRulesReplace))

	listed, err := ts.service.ListRules(ctx, &gen.ListRulesPayload{ApikeyToken: nil, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, result, listed)

	profile, err := ts.service.GetProfile(ctx, &gen.GetProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: base.ID})
	require.NoError(t, err)
	require.Equal(t, 1, profile.RuleCount)
}

func TestReplaceRulesRejects(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	created, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)

	tests := []struct {
		name string
		rule *gen.DeviceProfileRuleInput
	}{
		{name: "unknown role", rule: &gen.DeviceProfileRuleInput{PrincipalUrn: "role:organization:0193f0a0-0000-7000-8000-000000000000", ProfileID: created.ID}},
		{name: "agent audience", rule: &gen.DeviceProfileRuleInput{PrincipalUrn: "agent:0193f0a0-0000-7000-8000-000000000000", ProfileID: created.ID}},
		{name: "not a URN", rule: &gen.DeviceProfileRuleInput{PrincipalUrn: "everyone", ProfileID: created.ID}},
		{name: "unknown profile", rule: &gen.DeviceProfileRuleInput{PrincipalUrn: "*", ProfileID: "0193f0a0-0000-7000-8000-000000000000"}},
		{name: "bad profile id", rule: &gen.DeviceProfileRuleInput{PrincipalUrn: "*", ProfileID: "nope"}},
		{name: "null entry", rule: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{tc.rule}})
			requireOopsCode(t, err, oops.CodeBadRequest)
		})
	}
}

func TestCheckPersonResolvesWithProvenance(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	bedrock, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)
	personal, err := ts.service.CreateProfile(ctx, &gen.CreateProfilePayload{
		ApikeyToken:  nil,
		SessionToken: nil,
		Name:         "Personal",
		Layer:        "user",
		Harnesses:    []string{"claude_code"},
		Configurations: []*gen.DeviceProfileConfiguration{{
			Type: "hard_coded_config",
			Body: map[string]any{"env": map[string]any{"DISABLE_TELEMETRY": "1"}},
		}},
	})
	require.NoError(t, err)
	rules, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "email:" + ts.email, ProfileID: personal.ID},
		{PrincipalUrn: "*", ProfileID: bedrock.ID},
	}})
	require.NoError(t, err)

	result, err := ts.service.CheckPerson(ctx, &gen.CheckPersonPayload{ApikeyToken: nil, SessionToken: nil, Email: ts.email})
	require.NoError(t, err)
	require.Len(t, result.Resolutions, 1)

	resolution := result.Resolutions[0]
	require.Equal(t, "claude_code", resolution.Harness)
	require.Equal(t, "user", resolution.Layer)
	require.Equal(t, map[string]any{
		"DISABLE_TELEMETRY":       "1",
		"CLAUDE_CODE_USE_BEDROCK": "1",
		"AWS_REGION":              "us-east-1",
		"AWS_PROFILE":             "dev",
	}, resolution.Settings["env"])
	require.Equal(t, "aws sso login --profile dev", resolution.Settings["awsAuthRefresh"])

	sources := map[string]string{}
	for _, source := range resolution.Provenance {
		require.NotNil(t, source.Pointer)
		sources[*source.Pointer] = source.RuleID
	}
	require.Equal(t, rules.Rules[0].ID, sources["/env/DISABLE_TELEMETRY"])
	require.Equal(t, rules.Rules[1].ID, sources["/env/AWS_REGION"])
	require.Equal(t, rules.Rules[1].ID, sources["/awsAuthRefresh"])
	require.Empty(t, resolution.OverriddenRules)

	other, err := ts.service.CheckPerson(ctx, &gen.CheckPersonPayload{ApikeyToken: nil, SessionToken: nil, Email: "someone-else@example.com"})
	require.NoError(t, err)
	require.Len(t, other.Resolutions, 1)
	require.NotContains(t, other.Resolutions[0].Settings["env"], "DISABLE_TELEMETRY")
}

func TestReadersNeedOrgRead(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	denied := authztest.WithExactGrants(t, ctx)

	_, err := ts.service.ListProfiles(denied, &gen.ListProfilesPayload{ApikeyToken: nil, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.ListRules(denied, &gen.ListRulesPayload{ApikeyToken: nil, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)

	reader := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgRead, authz.WildcardResource))
	_, err = ts.service.ListProfiles(reader, &gen.ListProfilesPayload{ApikeyToken: nil, SessionToken: nil})
	require.NoError(t, err)
}

func TestWritersAndCheckPersonNeedOrgAdmin(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	reader := authztest.WithExactGrants(t, ctx, authz.NewGrant(authz.ScopeOrgRead, authz.WildcardResource))

	_, err := ts.service.CreateProfile(reader, bedrockPayload("Bedrock"))
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.ReplaceRules(reader, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{}})
	requireOopsCode(t, err, oops.CodeForbidden)
	err = ts.service.DeleteProfile(reader, &gen.DeleteProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: "0193f0a0-0000-7000-8000-000000000000"})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.CheckPerson(reader, &gen.CheckPersonPayload{ApikeyToken: nil, SessionToken: nil, Email: ts.email})
	requireOopsCode(t, err, oops.CodeForbidden)
}

// A legacy API key carries no grants, so the authorization engine lets it
// through; every write and the person check refuse it outright.
func TestLegacyAPIKeysAreRefused(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer"}
	keyed.SessionID = nil
	legacy := contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)

	_, err := ts.service.CheckPerson(legacy, &gen.CheckPersonPayload{ApikeyToken: nil, SessionToken: nil, Email: ts.email})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.ListProfiles(legacy, &gen.ListProfilesPayload{ApikeyToken: nil, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.GetProfile(legacy, &gen.GetProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: uuid.NewString()})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.ListRules(legacy, &gen.ListRulesPayload{ApikeyToken: nil, SessionToken: nil})
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.CreateProfile(legacy, bedrockPayload("Bedrock"))
	requireOopsCode(t, err, oops.CodeForbidden)
	_, err = ts.service.ReplaceRules(legacy, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{}})
	requireOopsCode(t, err, oops.CodeForbidden)
}

// The person check previews the organization's policy and does not reveal
// whether staff blocked the address from the platform.
func TestCheckPersonIgnoresPlatformBlocks(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	bedrock, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)
	_, err = ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: bedrock.ID},
	}})
	require.NoError(t, err)

	users := usersrepo.New(ts.conn)
	_, err = users.UpsertUser(ctx, usersrepo.UpsertUserParams{ID: "blocked-outsider", Email: "outsider@example.com", DisplayName: "Outsider", PhotoUrl: conv.ToPGTextEmpty(""), Admin: false})
	require.NoError(t, err)
	open, err := ts.service.CheckPerson(ctx, &gen.CheckPersonPayload{ApikeyToken: nil, SessionToken: nil, Email: "outsider@example.com"})
	require.NoError(t, err)

	require.NoError(t, users.SetUserBlacklisted(ctx, usersrepo.SetUserBlacklistedParams{Blacklisted: true, ID: "blocked-outsider"}))
	userblock.Forget(ts.conn)
	blocked, err := ts.service.CheckPerson(ctx, &gen.CheckPersonPayload{ApikeyToken: nil, SessionToken: nil, Email: "outsider@example.com"})
	require.NoError(t, err)
	require.Equal(t, open, blocked)
}

func TestWritesRefuseStaleVersions(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	first, err := ts.service.CreateProfile(ctx, bedrockPayload("First"))
	require.NoError(t, err)
	second, err := ts.service.CreateProfile(ctx, bedrockPayload("Second"))
	require.NoError(t, err)

	// Two replacements confirmed against the same list: one wins.
	read, err := ts.service.ListRules(ctx, &gen.ListRulesPayload{ApikeyToken: nil, SessionToken: nil})
	require.NoError(t, err)
	saved, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, ExpectedVersion: &read.Version, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: first.ID},
	}})
	require.NoError(t, err)
	require.NotEqual(t, read.Version, saved.Version)
	_, err = ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, ExpectedVersion: &read.Version, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: second.ID},
	}})
	requireOopsCode(t, err, oops.CodeConflict)
	current, err := ts.service.ListRules(ctx, &gen.ListRulesPayload{ApikeyToken: nil, SessionToken: nil})
	require.NoError(t, err)
	require.Equal(t, saved.Version, current.Version)
	require.Len(t, current.Rules, 1)
	require.Equal(t, first.ID, current.Rules[0].ProfileID, "the winner's list is kept")

	// Emptying the list and filling it again never brings an old version back.
	emptied, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, ExpectedVersion: &current.Version, Rules: []*gen.DeviceProfileRuleInput{}})
	require.NoError(t, err)
	require.NotEqual(t, read.Version, emptied.Version)
	refilled, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, ExpectedVersion: &emptied.Version, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: first.ID},
	}})
	require.NoError(t, err)
	emptiedAgain, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, ExpectedVersion: &refilled.Version, Rules: []*gen.DeviceProfileRuleInput{}})
	require.NoError(t, err)
	require.NotEqual(t, emptied.Version, emptiedAgain.Version)
	_, err = ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, ExpectedVersion: &emptied.Version, Rules: []*gen.DeviceProfileRuleInput{}})
	requireOopsCode(t, err, oops.CodeConflict)

	// A profile edited since it was read is refused, for update and delete.
	update := &gen.UpdateProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: second.ID, Name: "Second", Layer: "user", Harnesses: []string{"claude_code"}, Configurations: second.Configurations, ExpectedVersion: &second.Version}
	updated, err := ts.service.UpdateProfile(ctx, update)
	require.NoError(t, err)
	require.NotEqual(t, second.Version, updated.Version)
	_, err = ts.service.UpdateProfile(ctx, update)
	requireOopsCode(t, err, oops.CodeConflict)
	err = ts.service.DeleteProfile(ctx, &gen.DeleteProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: second.ID, ExpectedVersion: &second.Version})
	requireOopsCode(t, err, oops.CodeConflict)
	err = ts.service.DeleteProfile(ctx, &gen.DeleteProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: second.ID, ExpectedVersion: &updated.Version})
	require.NoError(t, err)
}

// Rules whose audience no longer resolves, such as a deleted directory
// group, stay in the list and can be reordered or removed in one save.
func TestReplaceRulesKeepsStoredAudiences(t *testing.T) {
	t.Parallel()

	ctx, ts := newTestService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	profile, err := ts.service.CreateProfile(ctx, bedrockPayload("Bedrock"))
	require.NoError(t, err)
	profileID := uuid.MustParse(profile.ID)

	goneA := "role:organization:0193f0a0-0000-7000-8000-00000000000a"
	goneB := "role:organization:0193f0a0-0000-7000-8000-00000000000b"
	for i, audience := range []string{goneA, goneB} {
		_, err := repo.New(ts.conn).CreateRule(ctx, repo.CreateRuleParams{OrganizationID: authCtx.ActiveOrganizationID, Position: int32(i), PrincipalUrn: audience, ProfileID: profileID})
		require.NoError(t, err)
	}

	reordered, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: profile.ID},
		{PrincipalUrn: goneB, ProfileID: profile.ID},
		{PrincipalUrn: goneA, ProfileID: profile.ID},
	}})
	require.NoError(t, err, "stored audiences are kept even though they no longer resolve")
	require.Len(t, reordered.Rules, 3)

	pruned, err := ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: profile.ID},
	}})
	require.NoError(t, err)
	require.Len(t, pruned.Rules, 1)

	_, err = ts.service.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*gen.DeviceProfileRuleInput{
		{PrincipalUrn: goneA, ProfileID: profile.ID},
	}})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

// An expected_version that is present but empty is refused before the
// request reaches the service, so it can't skip the precondition.
func TestEmptyExpectedVersionIsRefused(t *testing.T) {
	t.Parallel()

	_, ts := newTestService(t)
	mux := goahttp.NewMuxer()
	deviceprofiles.Attach(mux, ts.service)

	request := httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/rpc/deviceProfiles.deleteProfile?id="+uuid.NewString()+"&expected_version=", nil)
	recorder := httptest.NewRecorder()
	mux.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusBadRequest, recorder.Code)
	require.Contains(t, recorder.Body.String(), "expected_version is empty")
}
