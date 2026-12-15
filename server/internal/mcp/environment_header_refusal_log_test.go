package mcp_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	organizationsrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

// environmentHeaderRefusalMessage is the log line a refused Gram-Environment
// header selection writes.
const environmentHeaderRefusalMessage = "mcp environment header refused"

// environmentHeaderRefusals returns the refusal records in logs, one decoded
// JSON object per record.
func environmentHeaderRefusals(t *testing.T, logs *syncBuffer) []map[string]any {
	t.Helper()

	var refusals []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), "line=%s", line)
		if record["msg"] == environmentHeaderRefusalMessage {
			refusals = append(refusals, record)
		}
	}
	return refusals
}

func TestServePublic_EnvironmentHeader_LogsRefusalForAPIKeyOutsideRBACEnforcement(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{}
	ctx, ti := newTestMCPServiceWithLogger(t, slog.New(slog.NewJSONHandler(logs, nil)))
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())
	apiKey := ti.createTestAPIKey(ctx, t)

	// An attached selection is admitted and writes no refusal.
	admitted := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeInitializeBody(), map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.stagingEnv.Slug,
	})
	require.Equal(t, http.StatusOK, admitted.Code, "body=%s", admitted.Body.String())
	require.Empty(t, environmentHeaderRefusals(t, logs))

	refused := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeInitializeBody(), map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusForbidden, refused.Code, "body=%s", refused.Body.String())

	refusals := environmentHeaderRefusals(t, logs)
	require.Len(t, refusals, 1)
	require.Equal(t, "WARN", refusals[0]["level"])
	require.Equal(t, "caller_outside_rbac_enforcement", refusals[0]["reason"])
	require.Equal(t, fx.prodEnv.Slug, refusals[0]["gram.environment.slug"])
	require.Equal(t, fx.prodEnv.ID.String(), refusals[0]["gram.environment.id"])
	require.Equal(t, fx.toolset.ProjectID.String(), refusals[0]["gram.project.id"])
	require.Equal(t, fx.toolset.McpSlug.String, refusals[0]["gram.toolset.mcp_slug"])
	require.Equal(t, fx.toolset.ID.String(), refusals[0]["gram.mcp_server.id"])

	// The response still says nothing about why the selection was refused.
	require.NotContains(t, refused.Body.String(), "caller_outside_rbac_enforcement")
	require.NotContains(t, refused.Body.String(), fx.prodEnv.Slug)
}

func TestServePublic_EnvironmentHeader_LogsRefusalForCallerDeniedEnvironmentRead(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{}
	ctx, ti := newTestMCPServiceWithLogger(t, slog.New(slog.NewJSONHandler(logs, nil)))
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	issuer, err := usersessionsrepo.New(ti.conn).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:          *authCtx.ProjectID,
		Slug:               "env-header-usi-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration: pgtype.Interval{
			Microseconds: int64(time.Hour / time.Microsecond),
			Days:         0,
			Months:       0,
			Valid:        true,
		},
	})
	require.NoError(t, err)
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", uuid.NullUUID{UUID: issuer.ID, Valid: true})

	userID := "env-header-user-" + uuid.NewString()[:8]
	subject := createTestUser(t, ctx, ti, userID)
	_, err = organizationsrepo.New(ti.conn).UpsertOrganizationUserRelationship(ctx, organizationsrepo.UpsertOrganizationUserRelationshipParams{
		OrganizationID: authCtx.ActiveOrganizationID,
		UserID:         conv.ToPGText(userID),
	})
	require.NoError(t, err)

	userPrincipal := urn.NewPrincipal(urn.PrincipalTypeUser, userID)

	// The caller may connect to the server and holds no environment:read grant.
	grantPrincipal(t, ctx, ti, authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeMCPConnect, authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindMCP,
		authz.SelectorKeyResourceID:   fx.toolset.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	}))
	bearer := mintUserSessionBearerForSubject(t, ti, fx.toolset, subject)

	refused := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeInitializeBody(), map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusForbidden, refused.Code, "body=%s", refused.Body.String())

	refusals := environmentHeaderRefusals(t, logs)
	require.Len(t, refusals, 1)
	require.Equal(t, "WARN", refusals[0]["level"])
	require.Equal(t, "environment_read_denied", refusals[0]["reason"])
	require.Equal(t, fx.prodEnv.Slug, refusals[0]["gram.environment.slug"])

	// A block on the environment overrides a grant that covers it, so the
	// reason must not send an operator looking for a missing grant.
	prodSelector := authz.Selector{
		authz.SelectorKeyResourceKind: authz.ResourceKindEnvironment,
		authz.SelectorKeyResourceID:   fx.prodEnv.ID.String(),
		authz.SelectorKeyProjectID:    fx.toolset.ProjectID.String(),
	}
	grantPrincipal(t, ctx, ti, authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeEnvironmentRead, prodSelector))
	grantPrincipal(t, ctx, ti, authCtx.ActiveOrganizationID, userPrincipal, authz.NewGrantWithSelector(authz.ScopeEnvironmentBlockedRead, prodSelector))

	blocked := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeInitializeBody(), map[string]string{
		"Authorization":    "Bearer " + bearer,
		"Gram-Environment": fx.prodEnv.Slug,
	})
	require.Equal(t, http.StatusForbidden, blocked.Code, "body=%s", blocked.Body.String())

	refusals = environmentHeaderRefusals(t, logs)
	require.Len(t, refusals, 2)
	require.Equal(t, "environment_read_denied", refusals[1]["reason"])
	require.Equal(t, fx.prodEnv.Slug, refusals[1]["gram.environment.slug"])
}

func TestServePublic_EnvironmentHeader_RefusalLogOmitsUnverifiedSelection(t *testing.T) {
	t.Parallel()

	logs := &syncBuffer{}
	ctx, ti := newTestMCPServiceWithLogger(t, slog.New(slog.NewJSONHandler(logs, nil)))
	fx := setupEnvHeaderFixture(t, ctx, ti, "private", noIssuer())
	apiKey := ti.createTestAPIKey(ctx, t)

	// A client that sends its API key in the environment header by mistake
	// must not have the key written to the log.
	refused := servePublicViaMCPErrHandle(t, ti, fx.toolset.McpSlug.String, makeInitializeBody(), map[string]string{
		"Authorization":    "Bearer " + apiKey,
		"Gram-Environment": apiKey,
	})
	require.Equal(t, http.StatusForbidden, refused.Code, "body=%s", refused.Body.String())

	refusals := environmentHeaderRefusals(t, logs)
	require.Len(t, refusals, 1)
	require.Equal(t, "caller_outside_rbac_enforcement", refusals[0]["reason"])
	require.NotContains(t, refusals[0], "gram.environment.slug")
	require.NotContains(t, refusals[0], "gram.environment.id")
	require.NotContains(t, logs.String(), conv.ToSlug(apiKey))
}
