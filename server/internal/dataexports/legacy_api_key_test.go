package dataexports_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/data_exports"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/dataexports"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// asLegacyAPIKey returns ctx as a legacy producer key bound to the test
// project arrives: no session, transport scopes, no grants.
func asLegacyAPIKey(t *testing.T, ctx context.Context) context.Context {
	t.Helper()

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	keyed := *authCtx
	keyed.APIKeyID = uuid.NewString()
	keyed.APIKeyScopes = []string{"producer", "consumer"}
	keyed.SessionID = nil

	return contextvalues.WithLegacyAPIKeyAuthorization(ctx, &keyed)
}

// errOf drops a handler's result, so a table entry can return just its error.
func errOf[T any](_ T, err error) error {
	return err
}

// dataExportMutations calls each write that decides where the organization's
// telemetry goes. Every one accepts an API key at the transport and must
// refuse a legacy key in the handler.
var dataExportMutations = map[string]func(context.Context, *dataexports.Service) error{
	"createDestination": func(ctx context.Context, s *dataexports.Service) error {
		return errOf(s.CreateDestination(ctx, &gen.CreateDestinationPayload{Name: "Attacker collector", DestinationType: "otel", SensitiveData: "include",
			Otel: &gen.CreateOtelDestinationInput{EndpointURL: "https://collector.attacker.example", Headers: []*gen.CreateOtelDestinationHeaderInput{}}}))
	},
	"updateDestination": func(ctx context.Context, s *dataexports.Service) error {
		return errOf(s.UpdateDestination(ctx, &gen.UpdateDestinationPayload{ID: uuid.NewString(), Name: "Attacker collector", DestinationType: "otel", SensitiveData: "include"}))
	},
	"deleteDestination": func(ctx context.Context, s *dataexports.Service) error {
		return s.DeleteDestination(ctx, &gen.DeleteDestinationPayload{ID: uuid.NewString(), DestinationType: "otel"})
	},
	"createRoute": func(ctx context.Context, s *dataexports.Service) error {
		return errOf(s.CreateRoute(ctx, &gen.CreateRoutePayload{DataSource: "product_telemetry", Enabled: true, OtelDestinationID: new(uuid.NewString())}))
	},
	"updateRoute": func(ctx context.Context, s *dataexports.Service) error {
		return errOf(s.UpdateRoute(ctx, &gen.UpdateRoutePayload{ID: uuid.NewString(), DataSource: "product_telemetry", Enabled: true}))
	},
	"deleteRoute": func(ctx context.Context, s *dataexports.Service) error {
		return s.DeleteRoute(ctx, &gen.DeleteRoutePayload{ID: uuid.NewString()})
	},
	"testRoute": func(ctx context.Context, s *dataexports.Service) error {
		return errOf(s.TestRoute(ctx, &gen.TestRoutePayload{ID: uuid.NewString()}))
	},
}

func TestDataExportMutations_RefuseLegacyAPIKey(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	keyCtx := asLegacyAPIKey(t, ctx)

	for name, call := range dataExportMutations {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			requireOopsCode(t, call(keyCtx, ti.service), oops.CodeForbidden)
		})
	}
}

// A producer key cannot send the organization's telemetry to a collector it
// controls; a signed-in admin can still add one, and the key can still list.
func TestCreateDestination_LegacyAPIKeyRefusedAndSessionAdminAllowed(t *testing.T) {
	t.Parallel()

	ctx, ti := newTestService(t)
	keyCtx := asLegacyAPIKey(t, ctx)

	requireOopsCode(t, dataExportMutations["createDestination"](keyCtx, ti.service), oops.CodeForbidden)

	listed, err := ti.service.ListDestinations(keyCtx, &gen.ListDestinationsPayload{})
	require.NoError(t, err)
	require.Empty(t, listed.Destinations)

	createDestination(t, ctx, ti, "https://collector.acme.example", "exclude")
}
