package usersessions_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/gateway_sessions"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/sessionlist"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func TestGatewaySessions_CredentialProjectBinding(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	auth, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	projectA := *auth.ProjectID
	issuer := seedOrganizationTierIssuer(t, ctx, ti.conn, "gateway-binding")
	subject := urn.NewUserSubject("example-user")
	_, err := seedUserSession(t, ctx, ti.conn, issuer, subject)
	require.NoError(t, err)
	sibling := createSiblingProject(t, ctx, ti.conn, "binding-sibling")
	seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(projectA), issuer, subject, "first.example.test")
	seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(sibling), issuer, subject, "second.example.test")
	secondSubject := urn.NewUserSubject("second-user")
	_, err = seedUserSession(t, ctx, ti.conn, issuer, secondSubject)
	require.NoError(t, err)
	seedUpstream(t, ctx, ti.conn, conv.ToNullUUID(projectA), issuer, secondSubject, "third.example.test")

	siblingAuth := *auth
	siblingAuth.ProjectID = &sibling
	siblingGateway := seedSessionGateway(t, contextvalues.SetAuthContext(ctx, &siblingAuth), ti, issuer).String()

	boundCtx := testenv.WithLegacyAPIKey(t, ctx, &projectA)
	unboundCtx := testenv.WithLegacyAPIKey(t, ctx, nil)

	t.Run("project-bound key sees its own project only", func(t *testing.T) {
		t.Parallel()
		got, err := ti.service.ListGatewaySessions(boundCtx, &gen.ListGatewaySessionsPayload{})
		require.NoError(t, err)
		require.Len(t, got.Items, 2)
		for _, item := range got.Items {
			require.Len(t, item.Upstreams, 1)
		}
		_, err = ti.service.ListGatewaySessionFacets(boundCtx, &gen.ListGatewaySessionFacetsPayload{})
		require.NoError(t, err)
	})

	t.Run("project-bound key may name its own project in any case", func(t *testing.T) {
		t.Parallel()
		own := strings.ToUpper(projectA.String())
		_, err := ti.service.ListGatewaySessions(boundCtx, &gen.ListGatewaySessionsPayload{ProjectID: &own})
		require.NoError(t, err)
		_, err = ti.service.ListGatewaySessionFacets(boundCtx, &gen.ListGatewaySessionFacetsPayload{ProjectID: &own})
		require.NoError(t, err)
	})

	t.Run("cursors do not carry across project scopes", func(t *testing.T) {
		t.Parallel()
		first, err := ti.service.ListGatewaySessions(unboundCtx, &gen.ListGatewaySessionsPayload{Limit: 1})
		require.NoError(t, err)
		require.NotNil(t, first.NextCursor)
		_, err = ti.service.ListGatewaySessions(boundCtx, &gen.ListGatewaySessionsPayload{Limit: 1, Cursor: first.NextCursor})
		requireOopsCode(t, err, oops.CodeBadRequest)
		_, err = ti.service.ListGatewaySessions(unboundCtx, &gen.ListGatewaySessionsPayload{Limit: 1, Cursor: first.NextCursor})
		require.NoError(t, err)
	})

	t.Run("project-bound key naming another project is refused", func(t *testing.T) {
		t.Parallel()
		other := sibling.String()
		_, err := ti.service.ListGatewaySessions(boundCtx, &gen.ListGatewaySessionsPayload{ProjectID: &other})
		requireOopsCode(t, err, oops.CodeForbidden)
		_, err = ti.service.ListGatewaySessionFacets(boundCtx, &gen.ListGatewaySessionFacetsPayload{ProjectID: &other})
		requireOopsCode(t, err, oops.CodeForbidden)
		_, err = ti.service.ListGatewaySessions(boundCtx, &gen.ListGatewaySessionsPayload{GatewayID: &siblingGateway})
		requireOopsCode(t, err, oops.CodeNotFound)
	})

	t.Run("combined selectors are invalid whichever project they name", func(t *testing.T) {
		t.Parallel()
		for _, project := range []uuid.UUID{projectA, sibling} {
			selector := project.String()
			_, err := ti.service.ListGatewaySessions(boundCtx, &gen.ListGatewaySessionsPayload{GatewayID: &siblingGateway, ProjectID: &selector})
			requireOopsCode(t, err, oops.CodeBadRequest)
			_, err = ti.service.ListGatewaySessionFacets(boundCtx, &gen.ListGatewaySessionFacetsPayload{GatewayID: &siblingGateway, ProjectID: &selector})
			requireOopsCode(t, err, oops.CodeBadRequest)
		}
	})

	t.Run("cursors issued for explicit selectors stay valid", func(t *testing.T) {
		t.Parallel()
		own := projectA.String()
		legacy := func(gatewayID, projectID string) *string {
			fingerprint := sessionlist.Fingerprint(auth.ActiveOrganizationID, gatewayID, projectID, "", "", "", "active", "newest", "", "")
			return new(sessionlist.Encode(time.Now(), uuid.New(), fingerprint))
		}
		_, err := ti.service.ListGatewaySessions(boundCtx, &gen.ListGatewaySessionsPayload{ProjectID: &own, Cursor: legacy("", own)})
		require.NoError(t, err)
		_, err = ti.service.ListGatewaySessions(unboundCtx, &gen.ListGatewaySessionsPayload{GatewayID: &siblingGateway, Cursor: legacy(siblingGateway, "")})
		require.NoError(t, err)
		_, err = ti.service.ListGatewaySessions(unboundCtx, &gen.ListGatewaySessionsPayload{Cursor: legacy("", "")})
		require.NoError(t, err)
	})

	t.Run("organization-wide key sees every project", func(t *testing.T) {
		t.Parallel()
		got, err := ti.service.ListGatewaySessions(unboundCtx, &gen.ListGatewaySessionsPayload{})
		require.NoError(t, err)
		upstreams := 0
		for _, item := range got.Items {
			upstreams += len(item.Upstreams)
		}
		require.Len(t, got.Items, 2)
		require.Equal(t, 3, upstreams)
	})
}
