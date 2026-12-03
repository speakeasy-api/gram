package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/billing"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

type deviceProfileToolFixture struct {
	reg       *Registrar
	principal Principal
	email     string
}

// newDeviceProfileToolFixture registers the live device profile tools over
// the real management API and returns a caller context holding the given
// organization scopes.
func newDeviceProfileToolFixture(t *testing.T, scopes ...authz.Scope) (context.Context, deviceProfileToolFixture) {
	t.Helper()

	logger, tracer := testenv.NewLogger(t), testenv.NewTracerProvider(t)
	db, err := platformMCPInfra.CloneTestDatabase(t, "platform_mcp_device_profiles")
	require.NoError(t, err)
	redisClient, err := platformMCPInfra.NewRedisClient(t, 0)
	require.NoError(t, err)
	sessionManager := testenv.NewTestManager(t, logger, tracer, db, redisClient, cache.Suffix("gram-local"), billing.NewStubClient(logger, tracer))
	ctx := authztest.InitAuthContext(t, t.Context(), db, sessionManager)

	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	require.NotNil(t, auth.Email)
	principal := Principal{UserID: auth.UserID, OrganizationID: auth.ActiveOrganizationID, ClientID: "device-profile-tools-test-client", Surface: SurfacePlatformMCP}

	engine := authz.NewEngine(logger, db, authztest.ChallengeLoggingAlwaysDisabled, workos.NewStubClient())
	management := deviceprofiles.NewService(logger, tracer, db, sessionManager, engine, audit.NewLogger())
	service := NewDeviceProfilesService(logger, management, db)
	require.NotNil(t, service)
	reg := newRegistrar(newTestMCPServer())
	registerDeviceProfileTools(reg, service)

	ctx = contextWithPrincipal(ctx, principal)
	grants := make([]authz.Grant, 0, len(scopes))
	for _, scope := range scopes {
		grants = append(grants, authz.NewGrant(scope, principal.OrganizationID))
	}
	ctx = authz.GrantsToContext(ctx, grants)
	return ctx, deviceProfileToolFixture{reg: reg, principal: principal, email: *auth.Email}
}

func (f deviceProfileToolFixture) call(t *testing.T, ctx context.Context, tool string, arguments map[string]any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(arguments)
	require.NoError(t, err)
	return descriptorByName(t, f.reg, tool).Invoke(ctx, raw)
}

func deviceProfileOutput[T any](t *testing.T, value any) T {
	t.Helper()
	out, ok := value.(T)
	require.True(t, ok, "unexpected tool output %T", value)
	return out
}

func deviceProfileRefusalOf(t *testing.T, err error) deviceProfileRefusal {
	t.Helper()
	refusal, ok := errors.AsType[*ToolRefusalError](err)
	require.True(t, ok, "expected a refusal, got %v", err)
	var payload deviceProfileRefusal
	require.NoError(t, json.Unmarshal([]byte(refusal.Payload), &payload), refusal.Payload)
	return payload
}

func bedrockProfileArguments(name string) map[string]any {
	return map[string]any{
		"name":      name,
		"layer":     "user",
		"harnesses": []string{"claude_code"},
		"configurations": []map[string]any{{
			"type": "inference_endpoint",
			"body": map[string]any{"provider": "bedrock", "region": "us-east-1", "aws_profile": "speakeasy-bedrock"},
		}},
	}
}

func TestDeviceProfileToolsSaveRulesAndCheckPerson(t *testing.T) {
	t.Parallel()
	ctx, f := newDeviceProfileToolFixture(t, authz.ScopeOrgRead, authz.ScopeOrgAdmin)

	// Check a person ignores the rollout flag, so it must not claim to show
	// what devices receive.
	description := descriptorByName(t, f.reg, operationCheckDeviceProfilePerson).Description
	require.Contains(t, description, "Preview the organization's matching device profile policy")
	require.Contains(t, description, "does not verify device delivery")

	arguments := bedrockProfileArguments("Dev - Bedrock us-east-1")
	arguments["confirmed"] = false
	_, err := f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.Equal(t, "confirmation_required", deviceProfileRefusalOf(t, err).Code)

	listed, err := f.call(t, ctx, operationListDeviceProfiles, map[string]any{})
	require.NoError(t, err)
	require.Empty(t, deviceProfileOutput[ListDeviceProfilesOutput](t, listed).Profiles, "an unconfirmed save changes nothing")

	arguments["confirmed"] = true
	saved, err := f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.NoError(t, err)
	profile := deviceProfileOutput[DeviceProfileWriteOutput](t, saved).Profile
	require.Equal(t, "Dev - Bedrock us-east-1", profile.Name)
	require.Equal(t, "user", profile.Layer)
	require.NotEmpty(t, profile.Version)

	rules, err := f.call(t, ctx, operationGetDeviceProfileRules, map[string]any{})
	require.NoError(t, err)
	before := deviceProfileOutput[DeviceProfileRulesOutput](t, rules)
	require.Empty(t, before.Rules)

	set, err := f.call(t, ctx, operationSetDeviceProfileRules, map[string]any{
		"rules":            []map[string]any{{"principal_urn": "*", "profile_id": profile.ID}, {"principal_urn": "email:" + f.email, "profile_id": profile.ID}},
		"expected_version": before.Version,
		"confirmed":        true,
	})
	require.NoError(t, err)
	after := deviceProfileOutput[DeviceProfileRulesOutput](t, set)
	require.Len(t, after.Rules, 2)
	require.NotEqual(t, before.Version, after.Version)
	require.NotEmpty(t, after.Warnings, "everyone above the person overrides every value the person rule sets")
	require.Equal(t, "rule_contributes_nothing", after.Warnings[0].Kind)
	require.Contains(t, after.Warnings[0].Message, "contributes nothing")

	_, err = f.call(t, ctx, operationSetDeviceProfileRules, map[string]any{
		"rules": []map[string]any{}, "expected_version": before.Version, "confirmed": true,
	})
	require.Equal(t, "conflict", deviceProfileRefusalOf(t, err).Code, "a stale version is refused")

	checked, err := f.call(t, ctx, operationCheckDeviceProfilePerson, map[string]any{"email": f.email})
	require.NoError(t, err)
	resolutions := deviceProfileOutput[CheckDeviceProfilePersonOutput](t, checked).Resolutions
	require.Len(t, resolutions, 1)
	require.Equal(t, "claude_code", resolutions[0].Harness)
	require.Equal(t, "user", resolutions[0].Layer)
	require.NotEmpty(t, resolutions[0].Provenance)
	require.Len(t, resolutions[0].OverriddenRules, 1)
	require.Equal(t, 1, resolutions[0].OverriddenRules[0].Position)

	_, err = f.call(t, ctx, operationDeleteDeviceProfile, map[string]any{"profile_id": profile.ID, "expected_version": profile.Version, "confirmed": true})
	refusal := deviceProfileRefusalOf(t, err)
	require.Equal(t, "conflict", refusal.Code, "a profile a rule applies cannot be deleted")
	require.Contains(t, refusal.Reason, "used by 2 rules")
}

func TestDeviceProfileToolsReturnValidationErrorsVerbatim(t *testing.T) {
	t.Parallel()
	ctx, f := newDeviceProfileToolFixture(t, authz.ScopeOrgRead, authz.ScopeOrgAdmin)

	arguments := bedrockProfileArguments("Contractors")
	arguments["configurations"] = []map[string]any{
		{"type": "inference_endpoint", "body": map[string]any{"provider": "bedrock", "region": "us-east-1", "aws_profile": "speakeasy-bedrock"}},
		{"type": "hard_coded_config", "body": map[string]any{"env": map[string]any{"AWS_REGION": "us-west-2"}}},
	}
	arguments["confirmed"] = true
	_, err := f.call(t, ctx, operationSaveDeviceProfile, arguments)
	refusal := deviceProfileRefusalOf(t, err)
	require.Equal(t, "invalid_request", refusal.Code)
	require.Contains(t, refusal.Reason, "AWS_REGION")
	require.Contains(t, refusal.Reason, "Inference endpoint")
}

func TestDeviceProfileToolsUpdateNeedsCurrentVersion(t *testing.T) {
	t.Parallel()
	ctx, f := newDeviceProfileToolFixture(t, authz.ScopeOrgRead, authz.ScopeOrgAdmin)

	arguments := bedrockProfileArguments("Default")
	arguments["configurations"] = []map[string]any{}
	arguments["confirmed"] = true
	saved, err := f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.NoError(t, err)
	profile := deviceProfileOutput[DeviceProfileWriteOutput](t, saved).Profile

	arguments["profile_id"] = profile.ID
	arguments["name"] = "Default renamed"
	arguments["expected_version"] = "2000-01-01T00:00:00Z"
	_, err = f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.Equal(t, "conflict", deviceProfileRefusalOf(t, err).Code)

	arguments["expected_version"] = profile.Version
	updated, err := f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.NoError(t, err)
	require.Equal(t, "Default renamed", deviceProfileOutput[DeviceProfileWriteOutput](t, updated).Profile.Name)

	_, err = f.call(t, ctx, operationDeleteDeviceProfile, map[string]any{"profile_id": profile.ID, "expected_version": deviceProfileOutput[DeviceProfileWriteOutput](t, updated).Profile.Version, "confirmed": true})
	require.NoError(t, err)
	_, err = f.call(t, ctx, operationGetDeviceProfile, map[string]any{"profile_id": profile.ID})
	require.Equal(t, "not_found", deviceProfileRefusalOf(t, err).Code)
}

func TestDeviceProfileToolsRefuseNonAdminWrites(t *testing.T) {
	t.Parallel()
	ctx, f := newDeviceProfileToolFixture(t, authz.ScopeOrgRead)

	listed, err := f.call(t, ctx, operationListDeviceProfiles, map[string]any{})
	require.NoError(t, err)
	require.Empty(t, deviceProfileOutput[ListDeviceProfilesOutput](t, listed).Profiles)

	arguments := bedrockProfileArguments("Dev")
	arguments["confirmed"] = true
	_, err = f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.Error(t, err)
	_, err = f.call(t, ctx, operationCheckDeviceProfilePerson, map[string]any{"email": f.email})
	require.Error(t, err)
}

func TestDeviceProfileToolsUnavailable(t *testing.T) {
	t.Parallel()
	reg := newRegistrar(newTestMCPServer())
	registerDeviceProfileTools(reg, nil)

	for _, name := range []string{operationListDeviceProfiles, operationGetDeviceProfile, operationSaveDeviceProfile, operationDeleteDeviceProfile, operationGetDeviceProfileRules, operationSetDeviceProfileRules, operationCheckDeviceProfilePerson} {
		descriptor := descriptorByName(t, reg, name)
		require.Equal(t, externalOnly, descriptor.Meta.Audiences, name)
	}
	ctx := contextWithPrincipal(t.Context(), Principal{UserID: "user", OrganizationID: "org", Surface: SurfacePlatformMCP})
	_, err := descriptorByName(t, reg, operationListDeviceProfiles).Invoke(ctx, []byte(`{}`))
	require.Equal(t, unavailableCode, deviceProfileRefusalOf(t, err).Code)
}

func TestDeviceProfileToolsRefuseNullListsAndBadEmails(t *testing.T) {
	t.Parallel()
	ctx, f := newDeviceProfileToolFixture(t, authz.ScopeOrgRead, authz.ScopeOrgAdmin)

	arguments := bedrockProfileArguments("Dev")
	arguments["confirmed"] = true
	saved, err := f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.NoError(t, err)
	profile := deviceProfileOutput[DeviceProfileWriteOutput](t, saved).Profile

	arguments["profile_id"] = profile.ID
	arguments["expected_version"] = profile.Version
	arguments["configurations"] = nil
	_, err = f.call(t, ctx, operationSaveDeviceProfile, arguments)
	require.Equal(t, "invalid_request", deviceProfileRefusalOf(t, err).Code, "null configurations never clear a profile")

	// A replacement that lost its target id must not become a create.
	lostID := bedrockProfileArguments("Unused name")
	lostID["confirmed"] = true
	lostID["expected_version"] = profile.Version
	for _, id := range []string{"", "  "} {
		lostID["profile_id"] = id
		_, err = f.call(t, ctx, operationSaveDeviceProfile, lostID)
		require.Equal(t, "invalid_request", deviceProfileRefusalOf(t, err).Code, "a versioned save without a profile id is refused")
	}
	listed, err := f.call(t, ctx, operationListDeviceProfiles, map[string]any{})
	require.NoError(t, err)
	for _, p := range deviceProfileOutput[ListDeviceProfilesOutput](t, listed).Profiles {
		require.NotEqual(t, "Unused name", p.Name, "no profile was created")
	}

	rules, err := f.call(t, ctx, operationGetDeviceProfileRules, map[string]any{})
	require.NoError(t, err)
	_, err = f.call(t, ctx, operationSetDeviceProfileRules, map[string]any{
		"rules": nil, "expected_version": deviceProfileOutput[DeviceProfileRulesOutput](t, rules).Version, "confirmed": true,
	})
	require.Equal(t, "invalid_request", deviceProfileRefusalOf(t, err).Code, "null rules never remove every rule")

	for _, email := range []string{"name@@example.com", "Name <name@example.com>", "no-at-sign"} {
		_, err = f.call(t, ctx, operationCheckDeviceProfilePerson, map[string]any{"email": email})
		require.Equal(t, "invalid_request", deviceProfileRefusalOf(t, err).Code, email)
	}
}
