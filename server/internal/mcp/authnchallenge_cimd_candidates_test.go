package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd/admission"
)

const candidateRedirectURI = "http://127.0.0.1:51423/callback"

func withMCPSlug(t *testing.T, req *http.Request, slug string) *http.Request {
	t.Helper()
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add("mcpSlug", slug)
	return req.WithContext(context.WithValue(t.Context(), chi.RouteCtxKey, rctx))
}

// signInAndDrain drives authorize, consent and the code exchange, then waits
// for any candidate write.
func signInAndDrain(t *testing.T, ti *testInstance, slug, clientID string) {
	t.Helper()
	verifier := pkceVerifier(t)
	w := doCIMDAuthorize(t, ti, slug, clientID, candidateRedirectURI, pkceChallenge(verifier))
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	loc, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	stateID := loc.Query().Get("state")
	require.NotEmpty(t, stateID)
	require.Contains(t, loc.Path, "/connect")

	cw := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleConsent(cw, withMCPSlug(t, httptest.NewRequest(http.MethodGet, "/mcp/"+slug+"/connect?state="+stateID, nil), slug)))
	require.Equal(t, http.StatusOK, cw.Code)

	stored, err := ti.authnChallengeCache.Get(t.Context(), "authnChallenge:"+stateID)
	require.NoError(t, err)
	form := url.Values{"state": {stateID}, "csrf_token": {stored.CSRFToken}, "action": {"approve"}}
	approve := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/connect", strings.NewReader(form.Encode()))
	approve.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	aw := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleConsent(aw, withMCPSlug(t, approve, slug)))
	require.Equal(t, http.StatusSeeOther, aw.Code)
	codeLoc, err := url.Parse(aw.Header().Get("Location"))
	require.NoError(t, err)
	code := codeLoc.Query().Get("code")
	require.NotEmpty(t, code)

	tokenForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {candidateRedirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	}
	tokenReq := httptest.NewRequest(http.MethodPost, "/mcp/"+slug+"/token", strings.NewReader(tokenForm.Encode()))
	tokenReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tw := httptest.NewRecorder()
	require.NoError(t, ti.service.HandleToken(tw, withMCPSlug(t, tokenReq, slug)))
	require.Equal(t, http.StatusOK, tw.Code, tw.Body.String())
	ti.service.DrainCIMDCandidates(t)
}

// authorizeAndDrain drives only the unauthenticated authorize leg.
func authorizeAndDrain(t *testing.T, ti *testInstance, slug, clientID string) {
	t.Helper()
	w := doCIMDAuthorize(t, ti, slug, clientID, candidateRedirectURI, pkceChallenge(pkceVerifier(t)))
	require.Equal(t, http.StatusFound, w.Code)
	ti.service.DrainCIMDCandidates(t)
}

// seedOpenToolset adds a public toolset behind its own issuer in mode.
func seedOpenToolset(t *testing.T, ctx context.Context, ti *testInstance, mode admission.Mode) hostedToolset {
	t.Helper()
	toolset, _, _ := seedPrivateToolsetWithIssuer(t, ctx, ti)
	setIssuerAdmissionMode(t, ctx, ti, toolset, mode)
	testenv.SetHostedMCP(t, ctx, ti.conn, toolset.ProjectID, toolset.ID, testenv.HostedMCP{Visibility: "public"})
	return toolset
}

func requireNoCandidates(t *testing.T, ctx context.Context, ti *testInstance) {
	t.Helper()
	candidates, err := testrepo.New(ti.conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Empty(t, candidates)
	sightings, err := testrepo.New(ti.conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	require.Empty(t, sightings)
}

// An unauthenticated /authorize fetches the document and writes the client
// row, but raises no candidate however many documents a caller hosts.
func TestCIMDCandidates_AuthorizeAloneRecordsNothing(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	fresh := startCIMDDocServer(t)

	authorizeAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)
	authorizeAndDrain(t, ti, toolset.McpSlug.String, fresh.clientID)
	require.Positive(t, ds.requests.Load())
	require.Positive(t, fresh.requests.Load())
	getCIMDClientRow(t, ctx, ti, toolset, ds.clientID)
	getCIMDClientRow(t, ctx, ti, toolset, fresh.clientID)

	requireNoCandidates(t, ctx, ti)
}

// A sign-in counts whether its document was fetched or served from cache.
func TestCIMDCandidates_CachedDocumentSignInRecords(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	authorizeAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)
	requireNoCandidates(t, ctx, ti)
	fetches := ds.requests.Load()
	require.Positive(t, fetches)

	signInAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)
	require.Equal(t, fetches, ds.requests.Load(), "the sign-in used the cached document")

	candidates, err := testrepo.New(ti.conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	require.Len(t, candidates, 1)
	require.Equal(t, ds.clientID, candidates[0].Url)
	sightings, err := testrepo.New(ti.conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	require.Len(t, sightings, 1)
	require.Equal(t, toolset.UserSessionIssuerID.UUID, sightings[0].UserSessionIssuerID)
}

func TestCIMDCandidates_RecordsUncoveredClientOncePerIssuer(t *testing.T) {
	t.Parallel()

	for _, mode := range []admission.Mode{admission.ModeOpen, admission.ModeReporting} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()

			ctx, ti, ds, toolset := newTestCIMDService(t)
			setIssuerAdmissionMode(t, ctx, ti, toolset, mode)
			other := seedOpenToolset(t, ctx, ti, mode)

			signInAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)
			first, err := testrepo.New(ti.conn).ListCimdClientCandidateSightingsFixture(ctx)
			require.NoError(t, err)
			require.Len(t, first, 1)

			signInAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)
			repeat, err := testrepo.New(ti.conn).ListCimdClientCandidateSightingsFixture(ctx)
			require.NoError(t, err)
			require.Len(t, repeat, 1)
			require.True(t, repeat[0].LastSeenAt.Time.After(first[0].LastSeenAt.Time), "a later sign-in is a sighting")

			signInAndDrain(t, ti, other.McpSlug.String, ds.clientID)

			candidates, err := testrepo.New(ti.conn).ListCimdClientCandidatesFixture(ctx)
			require.NoError(t, err)
			require.Len(t, candidates, 1)
			require.Equal(t, ds.clientID, candidates[0].Url)
			require.Equal(t, "CIMD Integration Client", candidates[0].ClientName.String)
			require.Equal(t, string(cimdcandidates.StatusPending), candidates[0].Status)

			sightings, err := testrepo.New(ti.conn).ListCimdClientCandidateSightingsFixture(ctx)
			require.NoError(t, err)
			require.Len(t, sightings, 2, "one sighting per issuer")
			got := []string{sightings[0].UserSessionIssuerID.String(), sightings[1].UserSessionIssuerID.String()}
			require.ElementsMatch(t, []string{toolset.UserSessionIssuerID.UUID.String(), other.UserSessionIssuerID.UUID.String()}, got)
		})
	}
}

func TestCIMDCandidates_CoveredClientNeverRecorded(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		document func(serverURL, clientID string) aivendors.Document
	}{
		{name: "enabled exact", document: func(_, clientID string) aivendors.Document {
			return aivendors.Document{URL: clientID, DisplayName: "Covered", Enabled: true, Pattern: false}
		}},
		{name: "disabled exact", document: func(_, clientID string) aivendors.Document {
			return aivendors.Document{URL: clientID, DisplayName: "Covered", Enabled: false, Pattern: false}
		}},
		{name: "enabled pattern", document: func(serverURL, _ string) aivendors.Document {
			return aivendors.Document{URL: serverURL + "/*/client.json", DisplayName: "Covered", Enabled: true, Pattern: true}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, ti, ds, toolset := newTestCIMDService(t)
			ti.aiCatalog.Publish(aivendors.NewSnapshot([]aivendors.Product{
				{ID: "covered", VendorKey: "covered", DisplayName: "Covered", Documents: []aivendors.Document{tc.document(ds.srv.URL, ds.clientID)}},
			}))

			signInAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)

			requireNoCandidates(t, ctx, ti)
		})
	}
}

func TestCIMDCandidates_PresetsRecordsNothing(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	setIssuerAdmissionMode(t, ctx, ti, toolset, admission.ModePresets)
	allowCustomCimdURL(t, ctx, ti, toolset, ds.clientID)

	signInAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)

	requireNoCandidates(t, ctx, ti)
}

func TestCIMDCandidates_CapStopsNewCandidatesOnly(t *testing.T) {
	t.Parallel()

	ctx, ti, ds, toolset := newTestCIMDService(t)
	other := seedOpenToolset(t, ctx, ti, admission.ModeOpen)
	// httptest TLS servers share one certificate, so the service trusts both.
	fresh := startCIMDDocServer(t)

	signInAndDrain(t, ti, other.McpSlug.String, ds.clientID)

	for i := range cimdcandidates.MaxPendingPerIssuer {
		filler := cimdcandidates.NewRecorder(ti.conn, testenv.NewMeterProvider(t), testenv.NewLogger(t))
		filler.Record(ctx, testenv.NewLogger(t), cimdcandidates.Sighting{URL: fmt.Sprintf("https://flood-%d.example.test/client.json", i), ClientName: "", UserSessionIssuerID: toolset.UserSessionIssuerID.UUID})
		filler.Close()
	}

	signInAndDrain(t, ti, toolset.McpSlug.String, fresh.clientID)
	signInAndDrain(t, ti, toolset.McpSlug.String, ds.clientID)

	candidates, err := testrepo.New(ti.conn).ListCimdClientCandidatesFixture(ctx)
	require.NoError(t, err)
	for _, c := range candidates {
		require.NotEqual(t, fresh.clientID, c.Url, "an issuer at its cap raises no new candidate")
	}
	sightings, err := testrepo.New(ti.conn).ListCimdClientCandidateSightingsFixture(ctx)
	require.NoError(t, err)
	var reach []string
	for _, s := range sightings {
		if s.Url == ds.clientID {
			reach = append(reach, s.UserSessionIssuerID.String())
		}
	}
	require.ElementsMatch(t, []string{other.UserSessionIssuerID.UUID.String(), toolset.UserSessionIssuerID.UUID.String()}, reach, "an existing candidate is still sighted")
}

// An ID-JAG exchange is a completed sign-in; a refused one records nothing.
func TestCIMDCandidates_IDJAGExchange(t *testing.T) {
	t.Parallel()

	for _, valid := range []bool{true, false} {
		t.Run(fmt.Sprintf("valid=%t", valid), func(t *testing.T) {
			t.Parallel()

			ctx, f := newIDJAGOutageFixture(t, true)
			// An empty catalog leaves the fixture's client uncovered.
			f.ti.aiCatalog.Publish(aivendors.NewSnapshot(nil))

			assertion := "not-an-assertion"
			if valid {
				assertion = f.assertion(t)
			}
			w := f.post(t, ctx, assertion)
			f.ti.service.DrainCIMDCandidates(t)

			candidates, err := testrepo.New(f.ti.conn).ListCimdClientCandidatesFixture(ctx)
			require.NoError(t, err)
			if !valid {
				require.NotEqual(t, http.StatusOK, w.Code)
				require.Empty(t, candidates)
				return
			}
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			require.Len(t, candidates, 1)
			require.Equal(t, f.clientID, candidates[0].Url)
			sightings, err := testrepo.New(f.ti.conn).ListCimdClientCandidateSightingsFixture(ctx)
			require.NoError(t, err)
			require.Len(t, sightings, 1)
			require.Equal(t, f.issuerID, sightings[0].UserSessionIssuerID)
		})
	}
}
