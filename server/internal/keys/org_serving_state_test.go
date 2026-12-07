package keys_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestKeyBasedAuth_OrganizationServingState(t *testing.T) {
	t.Parallel()

	cases := map[string]struct {
		whitelisted bool
		disabled    bool
		scope       string
		want        oops.Code
	}{
		"whitelisted and enabled":            {whitelisted: true, disabled: false, scope: "consumer", want: ""},
		"not whitelisted":                    {whitelisted: false, disabled: false, scope: "consumer", want: oops.CodeUnauthorized},
		"disabled":                           {whitelisted: true, disabled: true, scope: "consumer", want: oops.CodeUnauthorized},
		"enabled with missing scope":         {whitelisted: true, disabled: false, scope: "producer", want: oops.CodeForbidden},
		"not whitelisted with missing scope": {whitelisted: false, disabled: false, scope: "producer", want: oops.CodeUnauthorized},
		"disabled with missing scope":        {whitelisted: true, disabled: true, scope: "producer", want: oops.CodeUnauthorized},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, ti := newTestKeysService(t)
			authCtx, ok := contextvalues.GetAuthContext(ctx)
			require.True(t, ok)

			rawKey := "gram_local_" + uuid.NewString()
			keyHash, err := auth.GetAPIKeyHash(rawKey)
			require.NoError(t, err)
			created, err := keysrepo.New(ti.conn).CreateAPIKey(ctx, keysrepo.CreateAPIKeyParams{
				OrganizationID:  authCtx.ActiveOrganizationID,
				ProjectID:       uuid.NullUUID{UUID: *authCtx.ProjectID, Valid: true},
				CreatedByUserID: authCtx.UserID,
				Name:            "serving-state-key",
				KeyPrefix:       rawKey[:16],
				KeyHash:         keyHash,
				Scopes:          []string{"consumer"},
			})
			require.NoError(t, err)

			require.NoError(t, testrepo.New(ti.conn).SetOrganizationServingStateFixture(ctx, testrepo.SetOrganizationServingStateFixtureParams{
				Whitelisted: tc.whitelisted,
				Disabled:    tc.disabled,
				ID:          authCtx.ActiveOrganizationID,
			}))

			_, err = ti.keyAuth.KeyBasedAuth(ctx, rawKey, []string{tc.scope})
			if tc.want == "" {
				require.NoError(t, err)
				return
			}
			var oopsErr *oops.ShareableError
			require.ErrorAs(t, err, &oopsErr)
			require.Equal(t, tc.want, oopsErr.Code)

			// A refused request is not use, so it cannot keep a stale key alive.
			key, err := keysrepo.New(ti.conn).GetAPIKeyByID(ctx, keysrepo.GetAPIKeyByIDParams{ID: created.ID, OrganizationID: authCtx.ActiveOrganizationID})
			require.NoError(t, err)
			require.False(t, key.LastAccessedAt.Valid)
		})
	}
}
