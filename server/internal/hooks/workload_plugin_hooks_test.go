package hooks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	"github.com/speakeasy-api/gram/hooks/wire"
	gen "github.com/speakeasy-api/gram/server/gen/hooks"
	"github.com/speakeasy-api/gram/server/internal/auth/deviceagenttoken"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/mcpauthz/mcpauthztest"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/workloadidentity"
	workloadpolicyrepo "github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

// The relay on a headless box authenticates ingest hooks with its
// device-agent token. These requests arrive with no prior authentication, so
// the handlers authenticate them themselves.

func bearer(token string) *string {
	v := "Bearer " + token
	return &v
}

func workloadIngestPayload(workload hooksWorkload, project string) *gen.IngestPayload {
	payload := canonicalIngestPayload("claude", "session.started", "workload-"+uuid.NewString())
	payload.DeviceAgentToken = bearer(workload.token)
	payload.ProjectSlugInput = &project
	return payload
}

// The agent's org:hooks_ingest grant decides which project the relay's hooks
// may name.
func TestIngest_WorkloadHooksFollowTheAgentsProjectGrant(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)
	other := otherReadableProject(t, ctx, ti, workload)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	grantAgentHooksFor(t, ctx, ti, workload, *authCtx.ProjectID)

	_, err := ti.service.Ingest(context.Background(), workloadIngestPayload(workload, workload.projectSlug))
	require.NoError(t, err)

	_, err = ti.service.Ingest(context.Background(), workloadIngestPayload(workload, other.Slug))
	requireShareableCode(t, err, oops.CodeForbidden)
}

// A relay that names no project is refused, as the other hooks methods refuse
// it.
func TestIngest_WorkloadWithoutGramProjectIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)

	_, err := ti.service.Ingest(context.Background(), workloadIngestPayload(workload, ""))
	requireShareableCode(t, err, oops.CodeForbidden)
}

// An agent with no hooks grant leaves its workload nowhere to send hooks.
func TestIngest_WorkloadWithoutTheHooksGrantIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)
	revokeAgentHooks(t, ctx, ti, workload)

	_, err := ti.service.Ingest(context.Background(), workloadIngestPayload(workload, workload.projectSlug))
	requireShareableCode(t, err, oops.CodeForbidden)
}

// A revoked device's token is refused on its next request with 401, so the
// relay exchanges again (and is refused there too) instead of retrying.
func TestIngest_RevokedWorkloadIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)

	_, err := ti.service.Ingest(context.Background(), workloadIngestPayload(workload, workload.projectSlug))
	require.NoError(t, err)

	withdrawn, err := workloadpolicyrepo.New(ti.conn).SoftDeleteWorkloadAgentAssignmentForSubject(ctx, workloadpolicyrepo.SoftDeleteWorkloadAgentAssignmentForSubjectParams{
		OrganizationID:   workload.organizationID,
		WorkloadIssuerID: workload.issuerID,
		MatchKind:        string(workloadidentity.MatchKindExact),
		Subject:          workload.subject,
	})
	require.NoError(t, err)
	require.Len(t, withdrawn, 1)

	_, err = ti.service.Ingest(context.Background(), workloadIngestPayload(workload, workload.projectSlug))
	requireShareableCode(t, err, oops.CodeUnauthorized)
}

// A token not signed by the platform key never reaches the unauthenticated
// paths: it is refused outright.
func TestIngest_ForgedWorkloadTokenIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)
	token, _, err := deviceagenttoken.New(mcpauthztest.NewIssuer(t), nil).Mint(workload.organizationID, urn.NewWorkloadPrincipal(uuid.New(), workload.subject), time.Now())
	require.NoError(t, err)
	forged := workload
	forged.token = token

	_, err = ti.service.Ingest(context.Background(), workloadIngestPayload(forged, workload.projectSlug))
	requireShareableCode(t, err, oops.CodeUnauthorized)
}

func TestIngest_WorkloadReceivesPolicyBlock(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	ti.service.riskScanner = stubBlockingShadowMCPScanner{}
	workload := newHooksWorkload(t, ctx, ti)

	payload := shadowMCPDenyPayload("workload-shadow-deny-"+uuid.NewString(), "call-"+uuid.NewString())
	payload.DeviceAgentToken = bearer(workload.token)
	project := workload.projectSlug
	payload.ProjectSlugInput = &project

	result, err := ti.service.Ingest(context.Background(), payload)
	require.NoError(t, err)
	require.NotNil(t, result)
	require.Equal(t, "deny", result.Decision, "an unauthenticated request would be acknowledged with allow")
	require.Equal(t, true, result.Effects[wire.WorkloadAuthenticatedEffect], "a denial is acknowledged as authenticated too")
}

// A sender whose proxy attaches the token cannot tell whether one was
// attached, or whether the server is one that predates this mark and answers
// a credential-less request with an allow. The server says when a device-agent
// token authenticated the request. A request with a key is never marked, and
// one with no credential is refused.
func TestIngest_OnlyWorkloadAuthenticatedResponsesAreAcknowledged(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)

	result, err := ti.service.Ingest(context.Background(), workloadIngestPayload(workload, workload.projectSlug))
	require.NoError(t, err)
	require.Equal(t, "allow", result.Decision)
	require.Equal(t, true, result.Effects[wire.WorkloadAuthenticatedEffect])

	_, err = ti.service.Ingest(context.Background(), canonicalIngestPayload("claude", "session.started", "anonymous-"+uuid.NewString()))
	requireShareableCode(t, err, oops.CodeUnauthorized)

	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return ctx, nil })
	keyed := canonicalIngestPayload("claude", "session.started", "keyed-"+uuid.NewString())
	key, slug := "gram_local_test", workload.projectSlug
	keyed.ApikeyToken = &key
	keyed.ProjectSlugInput = &slug
	withKey, err := ti.service.Ingest(context.Background(), keyed)
	require.NoError(t, err)
	require.Equal(t, "allow", withKey.Decision)
	require.NotContains(t, withKey.Effects, wire.WorkloadAuthenticatedEffect)
}

// countingShadowMCPScanner is the blocking policy stub, counting every time
// policy is consulted.
type countingShadowMCPScanner struct {
	stubBlockingShadowMCPScanner
	consulted *atomic.Int64
}

func (s countingShadowMCPScanner) ScanForEnforcement(ctx context.Context, req risk.RealtimeScanRequest) (*risk.ScanResult, error) {
	s.consulted.Add(1)
	return s.stubBlockingShadowMCPScanner.ScanForEnforcement(ctx, req)
}

func (s countingShadowMCPScanner) LookupShadowMCPBlockingPolicy(ctx context.Context, organizationID string, projectID uuid.UUID, userID string) (*risk.ShadowMCPPolicy, error) {
	s.consulted.Add(1)
	return s.stubBlockingShadowMCPScanner.LookupShadowMCPBlockingPolicy(ctx, organizationID, projectID, userID)
}

func (s countingShadowMCPScanner) HasEnabledShadowMCPPolicy(ctx context.Context, projectID uuid.UUID) (bool, error) {
	s.consulted.Add(1)
	return s.stubBlockingShadowMCPScanner.HasEnabledShadowMCPPolicy(ctx, projectID)
}

// A sender whose proxy attaches the token names the organization it is
// configured for. A token for any other organization is refused before policy
// is consulted, before anything is stored, and with no result that could carry
// the other organization's settings or an acknowledgement. The same request
// naming the token's own organization is evaluated.
func TestIngest_WorkloadForAnotherOrganizationThanExpectedIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	ti.service.productFeatures = alwaysEnabledFeatures{}
	consulted := &atomic.Int64{}
	ti.service.riskScanner = countingShadowMCPScanner{stubBlockingShadowMCPScanner: stubBlockingShadowMCPScanner{}, consulted: consulted}
	workload := newHooksWorkload(t, ctx, ti)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)

	sessionID := "workload-other-org-" + uuid.NewString()
	payload := shadowMCPDenyPayload(sessionID, "call-"+uuid.NewString())
	payload.DeviceAgentToken = bearer(workload.token)
	project := workload.projectSlug
	payload.ProjectSlugInput = &project

	mismatched := middleware.WithHookExpectedOrganization(context.Background(), "org_01Hx7rQkPzT9sN3mVbJw2eYd")
	result, err := ti.service.Ingest(mismatched, payload)
	requireShareableCode(t, err, oops.CodeForbidden)
	require.Nil(t, result, "a refusal carries no settings and no acknowledgement")
	require.Zero(t, consulted.Load(), "policy is not consulted for a mismatched organization")
	requireNothingRecorded(t, ctx, ti, sessionID, *authCtx.ProjectID)
	requireNothingRecorded(t, ctx, ti, workload.actor.String()+":"+sessionID, *authCtx.ProjectID)

	matched := middleware.WithHookExpectedOrganization(context.Background(), workload.organizationID)
	result, err = ti.service.Ingest(matched, payload)
	require.NoError(t, err)
	require.Equal(t, "deny", result.Decision)
	require.Equal(t, true, result.Effects[wire.WorkloadAuthenticatedEffect])
	require.Equal(t, true, result.Effects[wire.ExpectedOrganizationMatchedEffect], "the sender is told its organization was checked")
	require.Positive(t, consulted.Load())
}

// A sender that names no organization is served as before: the binding is the
// sender's to ask for, and a relay that predates it never does.
func TestIngest_WorkloadNamingNoOrganizationIsUnchanged(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)

	result, err := ti.service.Ingest(context.Background(), workloadIngestPayload(workload, workload.projectSlug))
	require.NoError(t, err)
	require.Equal(t, "allow", result.Decision)
	require.Equal(t, true, result.Effects[wire.WorkloadAuthenticatedEffect])
	require.NotContains(t, result.Effects, wire.ExpectedOrganizationMatchedEffect)
}

// The binding holds for a key too: whatever authenticated the request, a
// sender that named an organization is not served by another.
func TestIngest_KeyForAnotherOrganizationThanExpectedIsRefused(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	ti.service.auth = stubAuthorizer(func() (context.Context, error) { return ctx, nil })
	sessionID := "keyed-other-org-" + uuid.NewString()
	keyed := canonicalIngestPayload("claude", "session.started", sessionID)
	key, slug := "gram_local_test", *authCtx.ProjectSlug
	keyed.ApikeyToken = &key
	keyed.ProjectSlugInput = &slug

	_, err := ti.service.Ingest(middleware.WithHookExpectedOrganization(context.Background(), "org_01Hx7rQkPzT9sN3mVbJw2eYd"), keyed)
	requireShareableCode(t, err, oops.CodeForbidden)
	requireNothingRecorded(t, ctx, ti, sessionID, *authCtx.ProjectID)

	_, err = ti.service.Ingest(middleware.WithHookExpectedOrganization(context.Background(), authCtx.ActiveOrganizationID), keyed)
	require.NoError(t, err)
}

// postWorkloadIngest sends one hook through the mounted route, as the relay
// behind a proxy does: the token in Authorization, the project and, when
// given, the expected organization in headers. The request is authenticated at
// the HTTP boundary, before the handler runs.
func postWorkloadIngest(t *testing.T, server *httptest.Server, workload hooksWorkload, expectedOrganization string) (int, map[string]any) {
	t.Helper()
	body := `{"schema_version":"` + hookIngestSchemaV1 + `","source":{"adapter":"claude"},"session":{"id":"workload-http-` + uuid.NewString() + `"},"event":{"type":"session.started"}}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, server.URL+"/rpc/hooks.ingest", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+workload.token)
	req.Header.Set("Gram-Project", workload.projectSlug)
	if expectedOrganization != "" {
		req.Header.Set(wire.HeaderExpectedOrganization, expectedOrganization)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { require.NoError(t, resp.Body.Close()) }()
	var decoded struct {
		Effects map[string]any `json:"effects"`
	}
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	if resp.StatusCode == http.StatusOK {
		require.NoError(t, json.Unmarshal(raw, &decoded))
	}
	return resp.StatusCode, decoded.Effects
}

// Through the mounted route, where the request is authenticated before the
// handler runs, a workload's response still carries both marks the relay
// requires, and a token for another organization than the one named is
// refused.
func TestIngestHTTP_WorkloadIsAcknowledgedAndHeldToItsOrganization(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestHooksService(t)
	workload := newHooksWorkload(t, ctx, ti)
	mux := goahttp.NewMuxer()
	mux.Use(middleware.HookDeviceTelemetry)
	Attach(mux, ti.service)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	status, effects := postWorkloadIngest(t, server, workload, workload.organizationID)
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, true, effects[wire.WorkloadAuthenticatedEffect])
	require.Equal(t, true, effects[wire.ExpectedOrganizationMatchedEffect])

	status, effects = postWorkloadIngest(t, server, workload, "")
	require.Equal(t, http.StatusOK, status)
	require.Equal(t, true, effects[wire.WorkloadAuthenticatedEffect])
	require.NotContains(t, effects, wire.ExpectedOrganizationMatchedEffect)

	status, _ = postWorkloadIngest(t, server, workload, "org_01Hx7rQkPzT9sN3mVbJw2eYd")
	require.Equal(t, http.StatusForbidden, status)
}
