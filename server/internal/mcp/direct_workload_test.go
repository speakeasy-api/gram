package mcp_test

import (
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oauthtest"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	workloadrepo "github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

func enableDirectWorkload(t *testing.T, f workloadGrantFixture) {
	t.Helper()
	q := workloadrepo.New(f.ti.conn)
	issuer, err := q.GetWorkloadIssuer(t.Context(), workloadrepo.GetWorkloadIssuerParams{OrganizationID: f.fx.orgID, ID: f.issuerID, ProjectID: uuid.NullUUID{UUID: f.fx.target.ProjectID, Valid: true}})
	require.NoError(t, err)
	_, err = q.UpdateWorkloadIssuer(t.Context(), workloadrepo.UpdateWorkloadIssuerParams{OrganizationID: f.fx.orgID, ID: f.issuerID, ProjectID: issuer.ProjectID, Name: issuer.Name, Description: issuer.Description, Tags: issuer.Tags, JwksUri: issuer.JwksUri, AllowAssertionReuse: pgtype.Bool{Bool: true, Valid: true}})
	require.NoError(t, err)
}

func directInferenceAudience(f workloadGrantFixture) string {
	return f.ti.serverURL.Scheme + "://" + f.ti.serverURL.Host + "/chat/completions?project_id=" + f.fx.target.ProjectID.String()
}

func TestDirectWorkloadActor(t *testing.T) {
	t.Parallel()
	f := newWorkloadGrantFixtureWithIdentity(t, testenv.NewLogger(t), "", nil, "", "actor/space/runtime")
	enableWorkloadInference(t, f)
	audience := directInferenceAudience(f)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: f.issuer.SigningKey()}, (&jose.SignerOptions{}).WithType("JWT").WithHeader(jose.HeaderKey("kid"), f.issuer.KeyID()))
	require.NoError(t, err)
	mint := func(subject, name string, expiry time.Time) string {
		claims := oauthtest.WorkloadClaims(f.issuer, subject, audience)
		claims.Expiry = jwt.NewNumericDate(expiry)
		raw, err := jwt.Signed(signer).Claims(claims).Claims(map[string]any{"actor.ate.dev": map[string]string{"atespace": "space", "actorName": name, "actorUID": "instance"}}).Serialize()
		require.NoError(t, err)
		return raw
	}
	authorize := f.ti.service.AuthorizeWorkloadInference
	expiry := time.Now().Add(5 * time.Minute)
	_, _, err = authorize(t.Context(), mint(f.subject, "runtime", expiry))
	require.Error(t, err)
	enableDirectWorkload(t, f)
	for _, raw := range []string{
		mint(f.subject, "other", expiry),
		mint("actor/space/other", "other", expiry),
		mint("worker-for-actor/space/runtime", "runtime", expiry),
		mint(f.subject, "runtime", time.Now().Add(-time.Second)),
		f.assertion(t, audience),
	} {
		_, handled, err := authorize(t.Context(), raw)
		require.True(t, handled)
		require.Error(t, err)
	}
	multi := oauthtest.WorkloadClaims(f.issuer, f.subject, audience)
	multi.Audience = jwt.Audience{"other", audience}
	_, handled, err := authorize(t.Context(), oauthtest.MintWorkloadAssertion(t, f.issuer, "JWT", multi))
	require.True(t, handled)
	require.Error(t, err)
	raw := mint(f.subject, "runtime", expiry)
	alias := requestorigin.WithContext(t.Context(), requestorigin.Origin{Surface: requestorigin.SurfaceCustomDomain, BaseURL: "https://alias.example", OrganizationID: "other", NetworkIngressID: uuid.Nil, NetworkIdentity: nil})
	_, handled, err = authorize(alias, raw)
	require.True(t, handled)
	require.Error(t, err)
	for i := range 2 {
		if i == 1 {
			f.ti.service.DisableDirectLookups()
		}
		ctx, handled, err := authorize(t.Context(), raw)
		require.True(t, handled)
		require.NoError(t, err)
		require.Equal(t, "instance", contextvalues.WorkloadActorUID(ctx))
	}
	// A cache hit must identify the complete signed token, not just its claims.
	parts := strings.Split(raw, ".")
	_, _, err = authorize(t.Context(), parts[0]+"."+parts[1]+".AAAA")
	require.Error(t, err)
	require.Empty(t, f.workloadSessions(t))
	unassignWorkloadAgent(t, t.Context(), f.ti, f.assignmentID)
	_, _, err = authorize(t.Context(), raw)
	require.Error(t, err)
}
