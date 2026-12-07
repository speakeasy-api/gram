package deviceprofiles_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/deviceprofiles"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles/repo"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
)

func newOrganization(t *testing.T, name string) (*pgxpool.Pool, string) {
	t.Helper()

	db, err := infra.CloneTestDatabase(t, "deviceprofiles")
	require.NoError(t, err)

	organizationID := "org_" + uuid.NewString()
	_, err = orgrepo.New(db).UpsertOrganizationMetadata(t.Context(), orgrepo.UpsertOrganizationMetadataParams{
		ID:             organizationID,
		Name:           name,
		Slug:           "org-" + uuid.NewString()[:8],
		WorkosID:       pgtype.Text{},
		Whitelisted:    pgtype.Bool{},
		CreationSource: pgtype.Text{},
		DefaultHost:    pgtype.Text{},
	})
	require.NoError(t, err)
	return db, organizationID
}

func createProfile(t *testing.T, db *pgxpool.Pool, organizationID string, name string, layer string, configs map[string]string) uuid.UUID {
	t.Helper()

	queries := repo.New(db)
	profile, err := queries.CreateProfile(t.Context(), repo.CreateProfileParams{
		OrganizationID: organizationID,
		Name:           name,
		Layer:          layer,
		Harnesses:      []string{"claude_code"},
	})
	require.NoError(t, err)
	for typ, body := range configs {
		_, err := queries.CreateProfileConfiguration(t.Context(), repo.CreateProfileConfigurationParams{
			OrganizationID: organizationID,
			ProfileID:      profile.ID,
			Type:           typ,
			Body:           []byte(body),
		})
		require.NoError(t, err)
	}
	return profile.ID
}

func createRule(t *testing.T, db *pgxpool.Pool, organizationID string, position int32, principal string, profileID uuid.UUID) uuid.UUID {
	t.Helper()

	rule, err := repo.New(db).CreateRule(t.Context(), repo.CreateRuleParams{
		OrganizationID: organizationID,
		Position:       position,
		PrincipalUrn:   principal,
		ProfileID:      profileID,
	})
	require.NoError(t, err)
	return rule.ID
}

func TestLoadMatchingRulesResolvesForPrincipals(t *testing.T) {
	t.Parallel()

	db, organizationID := newOrganization(t, "Loader Org")

	bedrock := createProfile(t, db, organizationID, "Bedrock", "user", map[string]string{
		"inference_endpoint": `{"provider":"bedrock","region":"us-east-1","aws_profile":"dev"}`,
	})
	team := createProfile(t, db, organizationID, "Team", "user", map[string]string{
		"hard_coded_config": `{"env":{"A":"1"}}`,
	})
	other := createProfile(t, db, organizationID, "Other team", "user", map[string]string{
		"hard_coded_config": `{"env":{"A":"2"}}`,
	})
	teamRule := createRule(t, db, organizationID, 0, "role:platform", team)
	createRule(t, db, organizationID, 1, "role:sales", other)
	defaultRule := createRule(t, db, organizationID, 2, "*", bedrock)

	rules, err := deviceprofiles.LoadMatchingRules(t.Context(), db, organizationID, []string{"*", "role:platform"})
	require.NoError(t, err)
	require.Len(t, rules, 2)
	require.Equal(t, teamRule, rules[0].ID)
	require.Equal(t, "Team", rules[0].Profile.Name)
	require.Equal(t, deviceprofiles.LayerUser, rules[0].Profile.Layer)
	require.Equal(t, []deviceprofiles.Harness{deviceprofiles.HarnessClaudeCode}, rules[0].Profile.Harnesses)
	require.Equal(t, defaultRule, rules[1].ID)
	require.Len(t, rules[1].Profile.Configurations, 1)

	resolved, err := deviceprofiles.Resolve(rules)
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	require.Equal(t, deviceprofiles.Settings{
		"env": map[string]any{
			"A":                       "1",
			"CLAUDE_CODE_USE_BEDROCK": "1",
			"AWS_REGION":              "us-east-1",
			"AWS_PROFILE":             "dev",
		},
		"awsAuthRefresh": "aws sso login --profile dev",
	}, resolved[0].Settings)
}

func TestLoadRulesSkipsDeletedProfilesAndReplacedRules(t *testing.T) {
	t.Parallel()

	db, organizationID := newOrganization(t, "Replace Org")
	queries := repo.New(db)

	kept := createProfile(t, db, organizationID, "Kept", "managed", nil)
	deleted := createProfile(t, db, organizationID, "Deleted", "user", nil)
	createRule(t, db, organizationID, 0, "*", kept)

	require.NoError(t, queries.DeleteRules(t.Context(), organizationID))
	keptRule := createRule(t, db, organizationID, 0, "role:platform", kept)
	createRule(t, db, organizationID, 1, "*", deleted)

	_, err := queries.DeleteProfile(t.Context(), repo.DeleteProfileParams{OrganizationID: organizationID, ID: deleted})
	require.NoError(t, err)

	rules, err := deviceprofiles.LoadRules(t.Context(), db, organizationID)
	require.NoError(t, err)
	require.Len(t, rules, 1)
	require.Equal(t, keptRule, rules[0].ID)
	require.Equal(t, deviceprofiles.LayerManaged, rules[0].Profile.Layer)
	require.Empty(t, rules[0].Profile.Configurations)

	matching, err := deviceprofiles.LoadMatchingRules(t.Context(), db, organizationID, []string{"*"})
	require.NoError(t, err)
	require.Empty(t, matching)
}

func TestLoadRulesIsScopedToOrganization(t *testing.T) {
	t.Parallel()

	db, organizationID := newOrganization(t, "Scoped Org")
	profile := createProfile(t, db, organizationID, "Mine", "user", nil)
	createRule(t, db, organizationID, 0, "*", profile)

	rules, err := deviceprofiles.LoadMatchingRules(t.Context(), db, "org_"+uuid.NewString(), []string{"*"})
	require.NoError(t, err)
	require.Empty(t, rules)
}

func TestLoadRulesAppliesTheSizeLimitToCompactBodies(t *testing.T) {
	t.Parallel()

	db, organizationID := newOrganization(t, "Loader Size Org")

	// Compact, this is under the 64 KiB limit; as Postgres returns jsonb,
	// with a space after every comma, it is over.
	body := `{"permissions":{"allow":[` + strings.Repeat(`"Read(*)",`, 5999) + `"Read(*)"]}}`
	mustConfig(t, deviceprofiles.ConfigurationTypeHardCodedConfig, body)
	profile := createProfile(t, db, organizationID, "Long permissions", "user", map[string]string{"hard_coded_config": body})
	createRule(t, db, organizationID, 0, "*", profile)

	rules, err := deviceprofiles.LoadRules(t.Context(), db, organizationID)
	require.NoError(t, err)
	require.Len(t, rules, 1)
	matching, err := deviceprofiles.LoadMatchingRules(t.Context(), db, organizationID, []string{"*"})
	require.NoError(t, err)
	require.Len(t, matching, 1)
}

func TestLoadMatchingRulesWithoutPrincipalsMatchesNothing(t *testing.T) {
	t.Parallel()

	db, organizationID := newOrganization(t, "Loader Empty Org")
	profile := createProfile(t, db, organizationID, "Default", "user", map[string]string{"hard_coded_config": `{"env":{"A":"1"}}`})
	createRule(t, db, organizationID, 0, "*", profile)

	rules, err := deviceprofiles.LoadMatchingRules(t.Context(), db, organizationID, nil)
	require.NoError(t, err)
	require.Empty(t, rules)
}

func TestQueriesRequireALiveProfile(t *testing.T) {
	t.Parallel()

	db, organizationID := newOrganization(t, "Loader Deleted Org")
	queries := repo.New(db)
	profile := createProfile(t, db, organizationID, "Doomed", "user", map[string]string{"hard_coded_config": `{"env":{"A":"1"}}`})
	_, err := queries.DeleteProfile(t.Context(), repo.DeleteProfileParams{OrganizationID: organizationID, ID: profile})
	require.NoError(t, err)

	configurations, err := queries.ListProfileConfigurations(t.Context(), repo.ListProfileConfigurationsParams{OrganizationID: organizationID, ProfileIds: []uuid.UUID{profile}})
	require.NoError(t, err)
	require.Empty(t, configurations, "a deleted profile's configurations are not listed")

	_, err = queries.CreateProfileConfiguration(t.Context(), repo.CreateProfileConfigurationParams{OrganizationID: organizationID, ProfileID: profile, Type: "inference_endpoint", Body: []byte(`{}`)})
	require.ErrorIs(t, err, pgx.ErrNoRows)
	_, err = queries.CreateRule(t.Context(), repo.CreateRuleParams{OrganizationID: organizationID, Position: 0, PrincipalUrn: "*", ProfileID: profile})
	require.ErrorIs(t, err, pgx.ErrNoRows)
}

func TestListRuleProfilesNeedsPrincipalsOrAllRules(t *testing.T) {
	t.Parallel()

	db, organizationID := newOrganization(t, "Loader Opt-in Org")
	profile := createProfile(t, db, organizationID, "Default", "user", map[string]string{"hard_coded_config": `{"env":{"A":"1"}}`})
	createRule(t, db, organizationID, 0, "*", profile)

	for _, principals := range [][]string{nil, {}} {
		rows, err := repo.New(db).ListRuleProfiles(t.Context(), repo.ListRuleProfilesParams{OrganizationID: organizationID, AllRules: false, PrincipalUrns: principals})
		require.NoError(t, err)
		require.Empty(t, rows, "no principals matches no rules")
	}
	rows, err := repo.New(db).ListRuleProfiles(t.Context(), repo.ListRuleProfilesParams{OrganizationID: organizationID, AllRules: true, PrincipalUrns: nil})
	require.NoError(t, err)
	require.Len(t, rows, 1)
}
