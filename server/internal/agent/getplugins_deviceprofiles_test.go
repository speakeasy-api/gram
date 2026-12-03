package agent_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	mockidp "github.com/speakeasy-api/gram/dev-idp/pkg/testidp"
	gen "github.com/speakeasy-api/gram/server/gen/agent"
	profilesgen "github.com/speakeasy-api/gram/server/gen/device_profiles"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// seedDeviceProfiles saves, through the management API, a wildcard Bedrock
// profile, a profile for the mock user that sets one more env variable, and
// a managed-layer profile for everyone. It returns the bedrock profile's id.
func seedDeviceProfiles(t *testing.T, ctx context.Context, ti *testInstance, personalEmail string) string {
	t.Helper()

	profiles := deviceprofiles.NewService(testenv.NewLogger(t), testenv.NewTracerProvider(t), ti.conn, ti.sessions, ti.authz, audit.NewLogger())
	create := func(name, layer string, config *profilesgen.DeviceProfileConfiguration) string {
		created, err := profiles.CreateProfile(ctx, &profilesgen.CreateProfilePayload{
			ApikeyToken:    nil,
			SessionToken:   nil,
			Name:           name,
			Layer:          layer,
			Harnesses:      []string{"claude_code"},
			Configurations: []*profilesgen.DeviceProfileConfiguration{config},
		})
		require.NoError(t, err)
		return created.ID
	}

	bedrock := create("Bedrock", "user", &profilesgen.DeviceProfileConfiguration{
		Type: "inference_endpoint",
		Body: map[string]any{"provider": "bedrock", "region": "us-east-1", "aws_profile": "dev"},
	})
	personal := create("Personal", "user", &profilesgen.DeviceProfileConfiguration{
		Type: "hard_coded_config",
		Body: map[string]any{"env": map[string]any{"DISABLE_TELEMETRY": "1"}},
	})
	lockedDown := create("Locked down", "managed", &profilesgen.DeviceProfileConfiguration{
		Type: "hard_coded_config",
		Body: map[string]any{"permissions": map[string]any{"disableBypassPermissionsMode": "disable"}},
	})

	_, err := profiles.ReplaceRules(ctx, &profilesgen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*profilesgen.DeviceProfileRuleInput{
		{PrincipalUrn: "email:" + personalEmail, ProfileID: personal},
		{PrincipalUrn: "*", ProfileID: bedrock},
		{PrincipalUrn: "*", ProfileID: lockedDown},
	}})
	require.NoError(t, err)
	return bedrock
}

func enableDeviceProfiles(ti *testInstance) {
	flags := &feature.InMemory{}
	flags.SetFlag(feature.FlagDeviceConfigProfiles, ti.orgID, true)
	ti.service.WithFeatures(flags)
}

func TestGetPlugins_DeviceProfilesOffWithoutFlag(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")

	before, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)

	seedDeviceProfiles(t, ctx, ti, mockidp.MockUserEmail)

	after, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)
	require.Nil(t, after.ToolConfig)
	require.Nil(t, after.ManagedToolConfig)
	require.Equal(t, before.Etag, after.Etag, "profiles change nothing until the organization's flag is on")
}

func TestGetPlugins_ServesUserLayerDeviceProfiles(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
	enableDeviceProfiles(ti)

	baseline, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)
	require.Nil(t, baseline.ToolConfig, "no profiles, no tool_config")
	require.Nil(t, baseline.ManagedToolConfig)

	bedrock := seedDeviceProfiles(t, ctx, ti, mockidp.MockUserEmail)

	res, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)
	require.Equal(t, map[string]map[string]any{
		"claude_code": {
			"env": map[string]any{
				"DISABLE_TELEMETRY":       "1",
				"CLAUDE_CODE_USE_BEDROCK": "1",
				"AWS_REGION":              "us-east-1",
				"AWS_PROFILE":             "dev",
			},
			"awsAuthRefresh": "aws sso login --profile dev",
		},
	}, res.ToolConfig, "user-layer profiles merge into tool_config; the managed-layer profile stays out")
	require.Equal(t, map[string]map[string]any{
		"claude_code": {
			"permissions": map[string]any{"disableBypassPermissionsMode": "disable"},
		},
	}, res.ManagedToolConfig, "managed-layer profiles fill managed_tool_config")
	require.NotEqual(t, baseline.Etag, res.Etag, "tool_config is part of the etag")

	again, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)
	require.Equal(t, res.Etag, again.Etag, "the same settings hash the same")

	profiles := deviceprofiles.NewService(testenv.NewLogger(t), testenv.NewTracerProvider(t), ti.conn, ti.sessions, ti.authz, audit.NewLogger())
	_, err = profiles.UpdateProfile(ctx, &profilesgen.UpdateProfilePayload{
		ApikeyToken:  nil,
		SessionToken: nil,
		ID:           bedrock,
		Name:         "Bedrock",
		Layer:        "user",
		Harnesses:    []string{"claude_code"},
		Configurations: []*profilesgen.DeviceProfileConfiguration{{
			Type: "inference_endpoint",
			Body: map[string]any{"provider": "bedrock", "region": "eu-west-1", "aws_profile": "dev"},
		}},
	})
	require.NoError(t, err)

	changed, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)
	changedEnv, ok := changed.ToolConfig["claude_code"]["env"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "eu-west-1", changedEnv["AWS_REGION"])
	require.NotEqual(t, res.Etag, changed.Etag, "a profile edit changes the etag")
}

func TestGetPlugins_DeviceProfilesMatchThePollingPerson(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
	enableDeviceProfiles(ti)

	// Only the wildcard rules reach the mock user; the personal profile is
	// for someone else.
	seedDeviceProfiles(t, ctx, ti, "someone-else@example.com")

	res, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)
	env, ok := res.ToolConfig["claude_code"]["env"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, env, "DISABLE_TELEMETRY")
	require.Equal(t, "us-east-1", env["AWS_REGION"])
}

func TestGetPlugins_ManagedDeviceProfilesAlone(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAgentService(t)
	publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
	enableDeviceProfiles(ti)

	baseline, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)

	profiles := deviceprofiles.NewService(testenv.NewLogger(t), testenv.NewTracerProvider(t), ti.conn, ti.sessions, ti.authz, audit.NewLogger())
	created, err := profiles.CreateProfile(ctx, &profilesgen.CreateProfilePayload{
		ApikeyToken:  nil,
		SessionToken: nil,
		Name:         "Vertex",
		Layer:        "managed",
		Harnesses:    []string{"claude_code"},
		Configurations: []*profilesgen.DeviceProfileConfiguration{{
			Type: "inference_endpoint",
			Body: map[string]any{"provider": "vertex", "region": "us-east5", "vertex_project_id": "inference-prod"},
		}},
	})
	require.NoError(t, err)
	_, err = profiles.ReplaceRules(ctx, &profilesgen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: []*profilesgen.DeviceProfileRuleInput{
		{PrincipalUrn: "*", ProfileID: created.ID},
	}})
	require.NoError(t, err)

	res, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
	require.NoError(t, err)
	require.Nil(t, res.ToolConfig)
	require.Contains(t, res.ManagedToolConfig, "claude_code")
	require.Equal(t, "gcloud auth application-default login", res.ManagedToolConfig["claude_code"]["gcpAuthRefresh"])
	require.NotEqual(t, baseline.Etag, res.Etag, "managed_tool_config is part of the etag")
}

// erroringFlags fails every local flag evaluation.
type erroringFlags struct{ feature.InMemory }

func (*erroringFlags) IsFlagEnabledLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (bool, error) {
	return false, errors.New("flag definitions unavailable")
}

func (*erroringFlags) EvaluateFlagLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (feature.Evaluation, error) {
	return feature.EvaluationIndeterminate, errors.New("flag definitions unavailable")
}

// undecidedFlags cannot decide any flag from its cached definitions, as
// PostHog reports before its definitions load or for a missing flag.
type undecidedFlags struct{ feature.InMemory }

func (*undecidedFlags) IsFlagEnabledLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (bool, error) {
	return false, nil
}

func (*undecidedFlags) EvaluateFlagLocal(context.Context, feature.Flag, string, map[string]string, map[string]string) (feature.Evaluation, error) {
	return feature.EvaluationIndeterminate, nil
}

func TestGetPlugins_FlagErrorKeepsDevicesSettings(t *testing.T) {
	t.Parallel()

	for name, flags := range map[string]feature.Provider{
		"evaluation error": &erroringFlags{},
		"undecided flag":   &undecidedFlags{},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, ti := newTestAgentService(t)
			publishMarketplace(t, ctx, ti.conn, ti.projectID, "tok")
			ti.service.WithFeatures(flags)

			before, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
			require.NoError(t, err, "with no profiles there is nothing to lose, so the poll goes on")
			require.Nil(t, before.ToolConfig)
			require.Nil(t, before.ManagedToolConfig)

			seedDeviceProfiles(t, ctx, ti, mockidp.MockUserEmail)

			res, err := ti.service.GetPlugins(ctx, &gen.GetPluginsPayload{Email: new(mockidp.MockUserEmail)})
			require.Nil(t, res, "no successful response that omits the settings")
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr, "a failed poll keeps the settings devices already applied")
			require.Equal(t, oops.CodeUnexpected, oopsErr.Code, "the poll fails with a server error, never a 200 without managed_tool_config")
		})
	}
}
