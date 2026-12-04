package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	candidaterepo "github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates/repo"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
)

func asStaffSubject(ctx context.Context, subject string) context.Context {
	return contextvalues.SetAdminAuthContext(ctx, &contextvalues.AdminAuthContext{OIDCSubject: subject, Email: "operator@example.test", Name: "Operator"})
}

// seedCandidateIssuer creates an issuer in organizationID, or a platform-wide
// one when it is empty.
func seedCandidateIssuer(t *testing.T, db testrepo.DBTX, slug, organizationID string) uuid.UUID {
	t.Helper()

	id, err := testrepo.New(db).InsertOrganizationTierUserSessionIssuerFixture(t.Context(), testrepo.InsertOrganizationTierUserSessionIssuerFixtureParams{
		OrganizationID:     conv.PtrToPGText(conv.PtrEmpty(organizationID)),
		Slug:               slug,
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: 3_600_000_000, Days: 0, Months: 0, Valid: true},
	})
	require.NoError(t, err)
	return id
}

// sightCandidate records a sighting through the production writer.
func sightCandidate(t *testing.T, db candidaterepo.DBTX, url, name string, issuerID uuid.UUID, seenAt time.Time) {
	t.Helper()

	n, err := candidaterepo.New(db).RecordSighting(t.Context(), candidaterepo.RecordSightingParams{
		LastSeenAt:          conv.ToPGTimestamptz(seenAt),
		UserSessionIssuerID: issuerID,
		Url:                 url,
		MaxPendingPerIssuer: cimdcandidates.MaxPendingPerIssuer,
		ClientName:          conv.ToPGTextEmpty(name),
		FirstSeenAt:         conv.ToPGTimestamptz(seenAt),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
}

func candidateIDByURL(t *testing.T, ctx context.Context, svc *Service, status, url string) string {
	t.Helper()

	page, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus(status)), Query: new(url)})
	require.NoError(t, err)
	require.Len(t, page.Candidates, 1)
	return page.Candidates[0].ID
}

func TestCIMDClientCandidates_RequireStaff(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)

	_, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: nil})
	requireOopsCode(t, err, oops.CodeUnauthorized)

	_, err = svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: uuid.NewString()})
	requireOopsCode(t, err, oops.CodeUnauthorized)

	_, err = svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: uuid.NewString(), Decision: "dismissed", Reason: new("noise")})
	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestCIMDClientCandidateRoutes_RequireStaffSession(t *testing.T) {
	t.Parallel()
	_, svc, db := newTestAdminService(t)
	issuer := seedCandidateIssuer(t, db, "route-issuer", "")
	sightCandidate(t, db, "https://route.example.test/client.json", "Route", issuer, time.Now())
	staffSession := makeAdminFeatureSession(t, t.Context(), svc, "operator@example.com")
	id := candidateIDByURL(t, asStaff(t.Context()), svc, "pending", "route.example.test")

	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	handler := SessionMiddleware(mux)

	nonStaff := newTestSessionService(t, newTestOIDCClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sub":"sub-admin","email":"person@external.test","email_verified":true,"hd":"external.test"}`))
	}))
	nonStaffSession := makeAdminFeatureSession(t, t.Context(), nonStaff, "person@external.test")
	nonStaffMux := goahttp.NewMuxer()
	Attach(nonStaffMux, nonStaff)
	nonStaffHandler := SessionMiddleware(nonStaffMux)

	type route struct{ method, path, body string }
	decide := route{http.MethodPost, "/admin/cimdClientCandidates.decide", `{"id":"` + id + `","decision":"customer_specific"}`}
	for _, r := range []route{
		{http.MethodGet, "/admin/cimdClientCandidates.list", ""},
		{http.MethodGet, "/admin/cimdClientCandidates.get?id=" + id, ""},
		decide,
	} {
		for name, tc := range map[string]struct {
			handler http.Handler
			cookie  string
			value   string
		}{
			"no cookie":        {handler: handler, cookie: "", value: ""},
			"customer session": {handler: handler, cookie: constants.SessionCookie, value: staffSession},
			"unknown session":  {handler: handler, cookie: constants.AdminSessionCookie, value: "invalid"},
			"non-staff":        {handler: nonStaffHandler, cookie: constants.AdminSessionCookie, value: nonStaffSession},
		} {
			req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
			req.Header.Set("Authorization", "Bearer customer-key")
			if tc.cookie != "" {
				req.AddCookie(&http.Cookie{Name: tc.cookie, Value: tc.value})
			}
			rec := httptest.NewRecorder()
			tc.handler.ServeHTTP(rec, req)
			require.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s", r.path, name)
		}
	}

	detail, err := svc.GetCIMDClientCandidate(asStaff(t.Context()), &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status, "rejected requests change nothing")

	for _, r := range []route{
		{http.MethodGet, "/admin/cimdClientCandidates.list", ""},
		{http.MethodGet, "/admin/cimdClientCandidates.get?id=" + id, ""},
		decide,
	} {
		req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
		req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: staffSession})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, "%s %s", r.path, rec.Body.String())
	}
}

func TestDecideCIMDClientCandidateRoute_RejectsUnknownFields(t *testing.T) {
	t.Parallel()
	_, svc, db := newTestAdminService(t)
	issuer := seedCandidateIssuer(t, db, "strict-issuer", "")
	sightCandidate(t, db, "https://strict.example.test/client.json", "Strict", issuer, time.Now())
	staffSession := makeAdminFeatureSession(t, t.Context(), svc, "operator@example.com")
	id := candidateIDByURL(t, asStaff(t.Context()), svc, "pending", "strict.example.test")

	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	handler := SessionMiddleware(mux)

	req := httptest.NewRequest(http.MethodPost, "/admin/cimdClientCandidates.decide",
		strings.NewReader(`{"id":"`+id+`","decision":"customer_specific","status":"approved"}`))
	req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: staffSession})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())

	detail, err := svc.GetCIMDClientCandidate(asStaff(t.Context()), &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
}

func TestListCIMDClientCandidatesRoute_SearchesByQ(t *testing.T) {
	t.Parallel()
	_, svc, db := newTestAdminService(t)
	issuer := seedCandidateIssuer(t, db, "search-route-issuer", "")
	sightCandidate(t, db, "https://wanted.search-route.example.test/client.json", "Wanted", issuer, time.Now())
	sightCandidate(t, db, "https://other.search-route.example.test/client.json", "Other", issuer, time.Now())
	staffSession := makeAdminFeatureSession(t, t.Context(), svc, "operator@example.com")

	mux := goahttp.NewMuxer()
	Attach(mux, svc)
	handler := SessionMiddleware(mux)

	list := func(rawQuery string) []string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin/cimdClientCandidates.list?"+rawQuery, nil)
		req.AddCookie(&http.Cookie{Name: constants.AdminSessionCookie, Value: staffSession})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var body struct {
			Candidates []struct {
				URL string `json:"url"`
			} `json:"candidates"`
		}
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
		urls := make([]string, 0, len(body.Candidates))
		for _, c := range body.Candidates {
			if strings.Contains(c.URL, "search-route.example.test") {
				urls = append(urls, c.URL)
			}
		}
		return urls
	}

	require.Equal(t, []string{"https://wanted.search-route.example.test/client.json"}, list("q=wanted.search-route"))
	require.Len(t, list("query=wanted.search-route"), 2, "the search travels as q only")
}

func TestListCIMDClientCandidates_DecidedTruncatesToNewest(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)
	svc.cimdCandidateListLimit = 2

	issuer := seedCandidateIssuer(t, db, "page-issuer", "")
	now := time.Now().UTC().Truncate(time.Second)
	fixtures := testrepo.New(db)
	for i, host := range []string{"first", "second", "third"} {
		url := "https://" + host + ".page.example.test/client.json"
		sightCandidate(t, db, url, "", issuer, now)
		require.NoError(t, fixtures.SetCimdClientCandidateStatusFixture(ctx, testrepo.SetCimdClientCandidateStatusFixtureParams{Status: "customer_specific", Url: url}))
		require.NoError(t, fixtures.SetCimdClientCandidateReviewedAtFixture(ctx, testrepo.SetCimdClientCandidateReviewedAtFixtureParams{ReviewedAt: conv.ToPGTimestamptz(now.Add(time.Duration(i) * time.Hour)), Url: url}))
	}

	page, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("customer_specific")), Query: new("page.example.test")})
	require.NoError(t, err)
	require.True(t, page.Truncated)
	require.Len(t, page.Candidates, 2)
	require.Equal(t, "https://third.page.example.test/client.json", page.Candidates[0].URL)
	require.Equal(t, "https://second.page.example.test/client.json", page.Candidates[1].URL)
	require.Equal(t, 1, page.Candidates[0].IssuerCount, "reach is computed for the page")
}

func TestListCIMDClientCandidates_ReachOrderAndFilters(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	seedOrg(t, ctx, db, orgFixture{id: "org_cand_a", name: "Candidate Org A", slug: "cand-a"})
	seedOrg(t, ctx, db, orgFixture{id: "org_cand_b", name: "Candidate Org B", slug: "cand-b"})
	a1 := seedCandidateIssuer(t, db, "cand-a-1", "org_cand_a")
	a2 := seedCandidateIssuer(t, db, "cand-a-2", "org_cand_a")
	b1 := seedCandidateIssuer(t, db, "cand-b-1", "org_cand_b")
	global := seedCandidateIssuer(t, db, "cand-global", "")

	now := time.Now().UTC().Truncate(time.Second)
	// Two organizations through three issuers.
	sightCandidate(t, db, "https://wide.example.test/client.json", "Wide Client", a1, now.Add(-3*time.Hour))
	sightCandidate(t, db, "https://wide.example.test/client.json", "Wide Client", a2, now.Add(-2*time.Hour))
	sightCandidate(t, db, "https://wide.example.test/client.json", "Wide Client", b1, now.Add(-time.Hour))
	// One organization plus a platform-wide issuer.
	sightCandidate(t, db, "https://shared.example.test/client.json", "Shared Host", a1, now)
	sightCandidate(t, db, "https://shared.example.test/client.json", "Shared Host", global, now)
	// One organization, two issuers.
	sightCandidate(t, db, "https://narrow.example.test/client.json", "", a1, now)
	sightCandidate(t, db, "https://narrow.example.test/client.json", "", a2, now)
	// Decided candidates stay out of the pending list.
	sightCandidate(t, db, "https://gone.example.test/client.json", "Gone", b1, now)
	require.NoError(t, testrepo.New(db).SetCimdClientCandidateStatusFixture(ctx, testrepo.SetCimdClientCandidateStatusFixtureParams{Status: "dismissed", Url: "https://gone.example.test/client.json"}))
	sightCandidate(t, db, "https://kept.example.test/client.json", "Kept", b1, now)
	require.NoError(t, testrepo.New(db).SetCimdClientCandidateStatusFixture(ctx, testrepo.SetCimdClientCandidateStatusFixtureParams{Status: "approved", Url: "https://kept.example.test/client.json"}))

	pending, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new("example.test")})
	require.NoError(t, err)
	require.False(t, pending.Truncated)
	require.Len(t, pending.Candidates, 3)

	wide, shared, narrow := pending.Candidates[0], pending.Candidates[1], pending.Candidates[2]
	require.Equal(t, "https://wide.example.test/client.json", wide.URL)
	require.Equal(t, "Wide Client", *wide.ClientName)
	require.Equal(t, "pending", wide.Status)
	require.Equal(t, 3, wide.IssuerCount)
	require.Equal(t, 2, wide.OrganizationCount)
	require.False(t, wide.PlatformWide)
	require.Nil(t, wide.ReviewedAt)

	require.Equal(t, "https://shared.example.test/client.json", shared.URL)
	require.Equal(t, 2, shared.IssuerCount)
	require.Equal(t, 1, shared.OrganizationCount, "a platform-wide issuer is not an organization")
	require.True(t, shared.PlatformWide, "a platform-wide issuer sorts ahead of more issuers in one organization")

	require.Equal(t, "https://narrow.example.test/client.json", narrow.URL)
	require.Nil(t, narrow.ClientName)
	require.Equal(t, 2, narrow.IssuerCount)
	require.Equal(t, 1, narrow.OrganizationCount)
	require.False(t, narrow.PlatformWide)

	byName, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new("  shared HOST ")})
	require.NoError(t, err)
	require.Len(t, byName.Candidates, 1)
	require.Equal(t, shared.ID, byName.Candidates[0].ID)

	byURL, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new("NARROW.example")})
	require.NoError(t, err)
	require.Len(t, byURL.Candidates, 1)
	require.Equal(t, narrow.ID, byURL.Candidates[0].ID)

	dismissed, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("dismissed")), Query: nil})
	require.NoError(t, err)
	require.Len(t, dismissed.Candidates, 1)
	require.Equal(t, "https://gone.example.test/client.json", dismissed.Candidates[0].URL)

	approved, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("approved")), Query: nil})
	require.NoError(t, err)
	require.Len(t, approved.Candidates, 1)
	require.Equal(t, "https://kept.example.test/client.json", approved.Candidates[0].URL)

	none, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("customer_specific")), Query: nil})
	require.NoError(t, err)
	require.Empty(t, none.Candidates)
}

func TestListCIMDClientCandidates_Truncated(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)
	svc.cimdCandidateListLimit = 2

	issuer := seedCandidateIssuer(t, db, "trunc-issuer", "")
	for _, host := range []string{"a", "b", "c"} {
		sightCandidate(t, db, "https://"+host+".trunc.example.test/client.json", "", issuer, time.Now())
	}

	page, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new("trunc.example")})
	require.NoError(t, err)
	require.True(t, page.Truncated)
	require.Len(t, page.Candidates, 2)

	exact, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: nil, Query: new("c.trunc.example")})
	require.NoError(t, err)
	require.False(t, exact.Truncated)
	require.Len(t, exact.Candidates, 1, "no status lists pending")
}

func TestGetCIMDClientCandidate_Sightings(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	seedOrg(t, ctx, db, orgFixture{id: "org_cand_detail", name: "Detail Org", slug: "detail-org"})
	orgIssuer := seedCandidateIssuer(t, db, "detail-org-issuer", "org_cand_detail")
	global := seedCandidateIssuer(t, db, "detail-global", "")

	now := time.Now().UTC().Truncate(time.Second)
	const url = "https://detail.example.test/client.json"
	sightCandidate(t, db, url, "Detail Client", orgIssuer, now.Add(-time.Hour))
	sightCandidate(t, db, url, "Detail Client", global, now)
	id := candidateIDByURL(t, ctx, svc, "pending", "detail.example.test")

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, url, detail.Candidate.URL)
	require.Equal(t, "Detail Client", *detail.Candidate.ClientName)
	require.Equal(t, "pending", detail.Candidate.Status)
	require.Nil(t, detail.Reason)
	require.Nil(t, detail.ReviewedBy)
	require.Nil(t, detail.Candidate.ReviewedAt)
	require.Nil(t, detail.DocumentID)
	require.Equal(t, 2, detail.Candidate.IssuerCount)
	require.Equal(t, 1, detail.Candidate.OrganizationCount)
	require.True(t, detail.Candidate.PlatformWide)
	require.False(t, detail.SightingsTruncated)
	require.Equal(t, now.Add(-time.Hour).Format(time.RFC3339), detail.Candidate.FirstSeenAt)
	require.Equal(t, now.Format(time.RFC3339), detail.Candidate.LastSeenAt)

	require.Len(t, detail.Sightings, 2)
	latest, earlier := detail.Sightings[0], detail.Sightings[1]
	require.Equal(t, global.String(), latest.UserSessionIssuerID, "most recent first")
	require.Equal(t, "detail-global", latest.IssuerSlug)
	require.Nil(t, latest.OrganizationID)
	require.Nil(t, latest.OrganizationName)
	require.Equal(t, orgIssuer.String(), earlier.UserSessionIssuerID)
	require.Equal(t, "detail-org-issuer", earlier.IssuerSlug)
	require.False(t, earlier.IssuerDeleted)
	require.Equal(t, "org_cand_detail", *earlier.OrganizationID)
	require.Equal(t, "Detail Org", *earlier.OrganizationName)
	require.Equal(t, "detail-org", *earlier.OrganizationSlug)
	require.Equal(t, now.Add(-time.Hour).Format(time.RFC3339), earlier.LastSeenAt)
}

func TestGetCIMDClientCandidate_SightingsTruncated(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	const url = "https://many.example.test/client.json"
	now := time.Now()
	for i := range maxListedCIMDClientCandidateSightings + 1 {
		issuer := seedCandidateIssuer(t, db, "many-"+uuid.NewString()[:8], "")
		sightCandidate(t, db, url, "", issuer, now.Add(time.Duration(i)*time.Second))
	}
	id := candidateIDByURL(t, ctx, svc, "pending", "many.example.test")

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.True(t, detail.SightingsTruncated)
	require.Len(t, detail.Sightings, maxListedCIMDClientCandidateSightings)
	require.Equal(t, maxListedCIMDClientCandidateSightings+1, detail.Candidate.IssuerCount, "the count covers every issuer")
}

func TestGetCIMDClientCandidate_NotFoundAndInvalidID(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)
	ctx = asStaff(ctx)

	_, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: uuid.NewString()})
	requireOopsCode(t, err, oops.CodeNotFound)

	_, err = svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: "not-a-uuid"})
	requireOopsCode(t, err, oops.CodeBadRequest)

	_, err = svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: uuid.NewString(), Decision: "customer_specific", Reason: nil})
	requireOopsCode(t, err, oops.CodeNotFound)

	_, err = svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: "not-a-uuid", Decision: "customer_specific", Reason: nil})
	requireOopsCode(t, err, oops.CodeBadRequest)
}

func TestDecideCIMDClientCandidate_RecordsDecision(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		decision string
		reason   *string
		want     *string
	}{
		{decision: "dismissed", reason: new("  Test noise  "), want: new("Test noise")},
		{decision: "customer_specific", reason: nil, want: nil},
		{decision: "customer_specific", reason: new("Built for one customer"), want: new("Built for one customer")},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			t.Parallel()
			ctx, svc, db := newTestAdminService(t)
			ctx = asStaffSubject(ctx, "staff-subject-1")

			issuer := seedCandidateIssuer(t, db, "decide-issuer", "")
			sightCandidate(t, db, "https://decide.example.test/client.json", "Decide", issuer, time.Now())
			id := candidateIDByURL(t, ctx, svc, "pending", "decide.example.test")

			before := time.Now()
			detail, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: gen.AdminCIMDClientCandidateDecision(tc.decision), Reason: tc.reason})
			require.NoError(t, err)
			require.Equal(t, tc.decision, detail.Candidate.Status)
			require.Equal(t, tc.want, detail.Reason)
			require.Equal(t, "user:staff-subject-1", *detail.ReviewedBy)
			require.NotNil(t, detail.Candidate.ReviewedAt)
			reviewedAt, err := time.Parse(time.RFC3339, *detail.Candidate.ReviewedAt)
			require.NoError(t, err)
			require.False(t, reviewedAt.Before(before.Truncate(time.Second)))
			require.Len(t, detail.Sightings, 1)

			pending, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new("decide.example.test")})
			require.NoError(t, err)
			require.Empty(t, pending.Candidates, "a decided candidate leaves the pending list")

			// A later sighting keeps the decision.
			sightCandidate(t, db, "https://decide.example.test/client.json", "Decide", issuer, time.Now())
			again, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
			require.NoError(t, err)
			require.Equal(t, tc.decision, again.Candidate.Status)
		})
	}
}

func TestDecideCIMDClientCandidate_DecisionIsFinal(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaffSubject(ctx, "staff-subject-1")

	issuer := seedCandidateIssuer(t, db, "final-issuer", "")
	sightCandidate(t, db, "https://final.example.test/client.json", "Final", issuer, time.Now())
	sightCandidate(t, db, "https://approved.example.test/client.json", "Approved", issuer, time.Now())
	require.NoError(t, testrepo.New(db).SetCimdClientCandidateStatusFixture(ctx, testrepo.SetCimdClientCandidateStatusFixtureParams{Status: "approved", Url: "https://approved.example.test/client.json"}))
	id := candidateIDByURL(t, ctx, svc, "pending", "final.example.test")
	approvedID := candidateIDByURL(t, ctx, svc, "approved", "approved.example.test")

	_, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: new("noise")})
	require.NoError(t, err)

	other := asStaffSubject(ctx, "staff-subject-2")
	for _, decision := range []string{"dismissed", "customer_specific"} {
		_, err = svc.DecideCIMDClientCandidate(other, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: gen.AdminCIMDClientCandidateDecision(decision), Reason: new("changed my mind")})
		requireOopsCode(t, err, oops.CodeConflict)

		_, err = svc.DecideCIMDClientCandidate(other, &gen.DecideCIMDClientCandidatePayload{ID: approvedID, Decision: gen.AdminCIMDClientCandidateDecision(decision), Reason: new("changed my mind")})
		requireOopsCode(t, err, oops.CodeConflict)
	}

	// The same staff member repeating the same decision gets it back, as a
	// retry after a lost response would.
	retried, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: new(" noise ")})
	require.NoError(t, err)
	require.Equal(t, "dismissed", retried.Candidate.Status)

	// The same staff member changing anything is still a conflict.
	_, err = svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "customer_specific", Reason: new("noise")})
	requireOopsCode(t, err, oops.CodeConflict)
	_, err = svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: new("other reason")})
	requireOopsCode(t, err, oops.CodeConflict)
	require.EqualError(t, err, "candidate is already dismissed")

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "dismissed", detail.Candidate.Status)
	require.Equal(t, "noise", *detail.Reason)
	require.Equal(t, "user:staff-subject-1", *detail.ReviewedBy)
}

func TestDecideCIMDClientCandidate_ConflictNamesTheDecision(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaffSubject(ctx, "staff-subject-1")

	issuer := seedCandidateIssuer(t, db, "phrase-issuer", "")
	sightCandidate(t, db, "https://phrase.example.test/client.json", "Phrase", issuer, time.Now())
	id := candidateIDByURL(t, ctx, svc, "pending", "phrase.example.test")

	_, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "customer_specific", Reason: nil})
	require.NoError(t, err)

	_, err = svc.DecideCIMDClientCandidate(asStaffSubject(ctx, "staff-subject-2"), &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: new("noise")})
	requireOopsCode(t, err, oops.CodeConflict)
	require.EqualError(t, err, "candidate is already marked customer-specific")
}

func TestCIMDClientCandidates_ReachCountsLiveIssuersOnly(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	seedOrg(t, ctx, db, orgFixture{id: "org_cand_live", name: "Live Org", slug: "live-org"})
	seedOrg(t, ctx, db, orgFixture{id: "org_cand_gone", name: "Gone Org", slug: "gone-org"})
	live := seedCandidateIssuer(t, db, "live-issuer", "org_cand_live")
	goneOrg := seedCandidateIssuer(t, db, "gone-org-issuer", "org_cand_gone")
	goneGlobal := seedCandidateIssuer(t, db, "gone-global", "")

	const url = "https://live.example.test/client.json"
	now := time.Now()
	sightCandidate(t, db, url, "Live", live, now)
	sightCandidate(t, db, url, "Live", goneOrg, now)
	sightCandidate(t, db, url, "Live", goneGlobal, now)
	fixtures := testrepo.New(db)
	require.NoError(t, fixtures.SoftDeleteUserSessionIssuerFixture(ctx, goneOrg))
	require.NoError(t, fixtures.SoftDeleteUserSessionIssuerFixture(ctx, goneGlobal))

	page, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: nil, Query: new("live.example.test")})
	require.NoError(t, err)
	require.Len(t, page.Candidates, 1)
	row := page.Candidates[0]
	require.Equal(t, 1, row.IssuerCount)
	require.Equal(t, 1, row.OrganizationCount)
	require.False(t, row.PlatformWide, "a deleted platform-wide issuer no longer counts")

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: row.ID})
	require.NoError(t, err)
	require.Equal(t, 1, detail.Candidate.IssuerCount)
	require.Equal(t, 1, detail.Candidate.OrganizationCount)
	require.False(t, detail.Candidate.PlatformWide)
	require.Len(t, detail.Sightings, 3, "deleted issuers are still listed")
	deleted := 0
	for _, sighting := range detail.Sightings {
		if sighting.IssuerDeleted {
			deleted++
		}
	}
	require.Equal(t, 2, deleted)
}

func TestCIMDClientCandidates_DeletedProjectStopsReach(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	seedOrg(t, ctx, db, orgFixture{id: "org_cand_project", name: "Project Org", slug: "project-org"})
	project, err := projectsrepo.New(db).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "cand-project", Slug: "cand-project", OrganizationID: "org_cand_project"})
	require.NoError(t, err)
	issuer, err := usersessionsrepo.New(db).CreateUserSessionIssuer(ctx, usersessionsrepo.CreateUserSessionIssuerParams{
		ProjectID:               project.ID,
		OrganizationID:          conv.ToPGText("org_cand_project"),
		Slug:                    "cand-project-issuer",
		AuthnChallengeMode:      "interactive",
		SessionDuration:         pgtype.Interval{Microseconds: 3_600_000_000, Days: 0, Months: 0, Valid: true},
		AuthorizationServerMode: pgtype.Text{String: "", Valid: false},
		UseAuthenticationHost:   pgtype.Bool{Bool: false, Valid: false},
	})
	require.NoError(t, err)
	sightCandidate(t, db, "https://project.example.test/client.json", "Project", issuer.ID, time.Now())
	id := candidateIDByURL(t, ctx, svc, "pending", "project.example.test")

	before, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, 1, before.Candidate.IssuerCount)
	require.False(t, before.Sightings[0].IssuerDeleted)

	// Deleting a project leaves its issuer rows undeleted.
	_, err = projectsrepo.New(db).DeleteProject(ctx, project.ID)
	require.NoError(t, err)

	page, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: nil, Query: new("project.example.test")})
	require.NoError(t, err)
	require.Len(t, page.Candidates, 1)
	require.Equal(t, 0, page.Candidates[0].IssuerCount)
	require.Equal(t, 0, page.Candidates[0].OrganizationCount)

	after, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, 0, after.Candidate.IssuerCount)
	require.Equal(t, 0, after.Candidate.OrganizationCount)
	require.Len(t, after.Sightings, 1, "the sighting is still listed")
	require.True(t, after.Sightings[0].IssuerDeleted, "and flagged like a deleted issuer")

	require.NoError(t, testrepo.New(db).SetCimdClientCandidateStatusFixture(ctx, testrepo.SetCimdClientCandidateStatusFixtureParams{Status: "dismissed", Url: "https://project.example.test/client.json"}))
	decided, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("dismissed")), Query: new("project.example.test")})
	require.NoError(t, err)
	require.Len(t, decided.Candidates, 1)
	require.Equal(t, 0, decided.Candidates[0].IssuerCount)
}

func TestListCIMDClientCandidates_DecidedNewestFirst(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	seedOrg(t, ctx, db, orgFixture{id: "org_cand_order", name: "Order Org", slug: "order-org"})
	wide := seedCandidateIssuer(t, db, "order-wide", "org_cand_order")
	narrow := seedCandidateIssuer(t, db, "order-narrow", "")
	now := time.Now().UTC().Truncate(time.Second)
	fixtures := testrepo.New(db)
	for _, c := range []struct {
		host       string
		reviewedAt *time.Time
	}{
		{host: "older", reviewedAt: new(now.Add(-2 * time.Hour))},
		{host: "newer", reviewedAt: new(now.Add(-time.Hour))},
		{host: "undated", reviewedAt: nil},
	} {
		url := "https://" + c.host + ".order.example.test/client.json"
		sightCandidate(t, db, url, "", narrow, now)
		if c.host == "older" {
			// Wider reach would sort it first in the pending order.
			sightCandidate(t, db, url, "", wide, now)
		}
		require.NoError(t, fixtures.SetCimdClientCandidateStatusFixture(ctx, testrepo.SetCimdClientCandidateStatusFixtureParams{Status: "dismissed", Url: url}))
		require.NoError(t, fixtures.SetCimdClientCandidateReviewedAtFixture(ctx, testrepo.SetCimdClientCandidateReviewedAtFixtureParams{ReviewedAt: conv.PtrToPGTimestamptz(c.reviewedAt), Url: url}))
	}

	page, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("dismissed")), Query: new("order.example.test")})
	require.NoError(t, err)
	require.Len(t, page.Candidates, 3)
	require.Equal(t, "https://newer.order.example.test/client.json", page.Candidates[0].URL)
	require.Equal(t, now.Add(-time.Hour).Format(time.RFC3339), *page.Candidates[0].ReviewedAt)
	require.Equal(t, "https://older.order.example.test/client.json", page.Candidates[1].URL)
	require.Equal(t, "https://undated.order.example.test/client.json", page.Candidates[2].URL, "no decision time sorts last")
}

func TestDecideCIMDClientCandidate_FreesTheIssuersPendingCap(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaffSubject(ctx, "staff-subject-1")

	issuer := seedCandidateIssuer(t, db, "cap-issuer", "")
	now := time.Now()
	for i := range cimdcandidates.MaxPendingPerIssuer {
		sightCandidate(t, db, "https://c"+strconv.Itoa(i)+".cap.example.test/client.json", "", issuer, now)
	}
	record := func(url string) int64 {
		n, err := candidaterepo.New(db).RecordSighting(ctx, candidaterepo.RecordSightingParams{
			LastSeenAt:          conv.ToPGTimestamptz(now),
			UserSessionIssuerID: issuer,
			Url:                 url,
			MaxPendingPerIssuer: cimdcandidates.MaxPendingPerIssuer,
			ClientName:          conv.ToPGTextEmpty(""),
			FirstSeenAt:         conv.ToPGTimestamptz(now),
		})
		require.NoError(t, err)
		return n
	}
	const overflow = "https://overflow.cap.example.test/client.json"
	require.Equal(t, int64(0), record(overflow), "the issuer is at its pending cap")

	page, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: nil, Query: new("cap.example.test")})
	require.NoError(t, err)
	decided := page.Candidates[0]
	_, err = svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: decided.ID, Decision: "dismissed", Reason: new("noise")})
	require.NoError(t, err)

	// A new sighting of the decided URL keeps it decided.
	require.Equal(t, int64(1), record(decided.URL))
	again, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: decided.ID})
	require.NoError(t, err)
	require.Equal(t, "dismissed", again.Candidate.Status)

	require.Equal(t, int64(1), record(overflow), "a decided candidate no longer counts toward the cap")
}

func TestDecideCIMDClientCandidate_ConcurrentDecisionsOneWins(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)

	issuer := seedCandidateIssuer(t, db, "race-issuer", "")
	sightCandidate(t, db, "https://race.example.test/client.json", "Race", issuer, time.Now())
	id := candidateIDByURL(t, asStaff(ctx), svc, "pending", "race.example.test")

	const racers = 8
	errs := make([]error, racers)
	var start, done sync.WaitGroup
	start.Add(1)
	for i := range racers {
		done.Go(func() {
			start.Wait()
			decision := "dismissed"
			if i%2 == 1 {
				decision = "customer_specific"
			}
			_, errs[i] = svc.DecideCIMDClientCandidate(asStaffSubject(ctx, "racer-"+string(rune('a'+i))), &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: gen.AdminCIMDClientCandidateDecision(decision), Reason: new("race")})
		})
	}
	start.Done()
	done.Wait()

	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
			continue
		}
		requireOopsCode(t, err, oops.CodeConflict)
	}
	require.Equal(t, 1, wins)
}

func TestDecideCIMDClientCandidate_RejectsInvalidInput(t *testing.T) {
	t.Parallel()
	ctx, svc, db := newTestAdminService(t)
	ctx = asStaff(ctx)

	issuer := seedCandidateIssuer(t, db, "invalid-issuer", "")
	sightCandidate(t, db, "https://invalid.example.test/client.json", "Invalid", issuer, time.Now())
	id := candidateIDByURL(t, ctx, svc, "pending", "invalid.example.test")

	for _, decision := range []string{"approved", "pending", "other"} {
		_, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: gen.AdminCIMDClientCandidateDecision(decision), Reason: new("why")})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
	for _, reason := range []*string{nil, new(""), new("   ")} {
		_, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: reason})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
	// JSON decoding already replaces invalid UTF-8, so a reason is only
	// checked for NUL.
	for _, text := range []string{"\x00", "a\x00b"} {
		_, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "customer_specific", Reason: new(text)})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}
	for _, text := range []string{"\x00", "a\x00b", "\xff"} {
		_, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new(text)})
		requireOopsCode(t, err, oops.CodeBadRequest)
	}

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status, "rejected input changes nothing")
}
