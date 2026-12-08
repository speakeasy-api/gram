package admin

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
)

// fakeCIMDInspector answers every fetch with result and records the addresses.
type fakeCIMDInspector struct {
	mu     sync.Mutex
	calls  []string
	result cimd.Inspection

	// during, when set, runs once while the first fetch is in flight.
	during func()
}

func (f *fakeCIMDInspector) Inspect(_ context.Context, clientID string) cimd.Inspection {
	f.mu.Lock()
	f.calls = append(f.calls, clientID)
	during := f.during
	f.during = nil
	result := f.result
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return result
}

func (f *fakeCIMDInspector) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func passingInspection(clientName string) cimd.Inspection {
	return cimd.Inspection{
		Outcome:    cimd.OutcomeValid,
		Document:   &cimd.Document{ClientName: clientName},
		HTTPStatus: 200,
		Reason:     "",
		Detail:     "The client ID metadata document is reachable and valid.",
	}
}

func failingInspection() cimd.Inspection {
	return cimd.Inspection{
		Outcome:    cimd.OutcomeInvalidDocument,
		Document:   nil,
		HTTPStatus: 200,
		Reason:     "client_id_mismatch",
		Detail:     "client_id in the document does not match the URL it was fetched from",
	}
}

// newApprovalService is a catalog edit service with a passing inspector, one
// live product and one pending candidate.
func newApprovalService(t *testing.T, url string) (context.Context, *Service, *fakeCIMDInspector, *platformCredentialLogs, *gen.AdminAIProduct, string) {
	t.Helper()
	ctx, svc, db, logs := newCatalogEditService(t)
	inspector := &fakeCIMDInspector{mu: sync.Mutex{}, calls: nil, result: passingInspection("Example Client"), during: nil}
	svc.SetCIMDInspector(inspector)

	product, err := svc.CreateAIProduct(ctx, &gen.CreateAIProductPayload{
		ID: "zz-approve-target", VendorKey: "zz-approve-vendor", DisplayName: "Approve Target",
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)

	issuer := seedCandidateIssuer(t, db, "approve-"+uuid.NewString()[:8], "")
	sightCandidate(t, db, url, "Example Client", issuer, time.Now())
	// The built-in products keep the catalog loadable when a test deletes its own.
	require.NoError(t, catalogseed.EnsureCatalog(ctx, db))

	logs.mu.Lock()
	logs.buf.Reset()
	logs.mu.Unlock()
	return ctx, svc, inspector, logs, product, candidateIDByURL(t, ctx, svc, "pending", url)
}

func approveOnto(id string, product *gen.AdminAIProduct) *gen.ApproveCIMDClientCandidatePayload {
	return &gen.ApproveCIMDClientCandidatePayload{ID: id, ProductID: new(product.ID), Revision: product.Revision}
}

func TestCIMDClientCandidateApproval_RequiresStaff(t *testing.T) {
	t.Parallel()
	ctx, svc, _ := newTestAdminService(t)
	svc.SetCIMDInspector(&fakeCIMDInspector{mu: sync.Mutex{}, calls: nil, result: passingInspection("x")})

	_, err := svc.ApproveCIMDClientCandidate(ctx, &gen.ApproveCIMDClientCandidatePayload{ID: uuid.NewString(), ProductID: new("x"), Revision: new(time.Now().Format(time.RFC3339Nano))})
	requireOopsCode(t, err, oops.CodeUnauthorized)

	_, err = svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: uuid.NewString()})
	requireOopsCode(t, err, oops.CodeUnauthorized)
}

func TestApproveCIMDClientCandidate_AddsVerifiedDocument(t *testing.T) {
	t.Parallel()
	const url = "https://approve.example.test/client.json"
	ctx, svc, inspector, logs, product, id := newApprovalService(t, url)
	// The host may serve another name by now; the document keeps the one
	// staff saw in the queue.
	inspector.result = passingInspection("Served Later")

	detail, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	actor := urn.NewPrincipal(urn.PrincipalTypeUser, catalogEditor).String()
	require.Equal(t, "approved", detail.Candidate.Status)
	require.NotNil(t, detail.Candidate.ReviewedAt)
	require.Equal(t, actor, *detail.ReviewedBy)
	require.Equal(t, product.ID, *detail.ProductID)
	require.Equal(t, "Approve Target", *detail.ProductName)
	require.NotNil(t, detail.DocumentID)
	require.Equal(t, []string{url}, inspector.calls)

	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	doc := documentByURL(t, after, url)
	require.Equal(t, *detail.DocumentID, doc.ID)
	require.Equal(t, "Example Client", doc.DisplayName)
	require.True(t, doc.Enabled)
	require.False(t, doc.IsPattern)
	require.NotNil(t, doc.VerifiedAt)
	require.Nil(t, doc.VerificationError)
	require.Equal(t, *product.Revision, *after.Revision, "a document leaves the product's own fields alone")

	requireCatalogLog(t, logs, "cimd_client_candidate:approve", product.ID, doc.ID, url, "Example Client")
	require.Contains(t, logs.String(), `"gram.cimd.candidate.id":"`+id+`"`)

	pending, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new("approve.example.test")})
	require.NoError(t, err)
	require.Empty(t, pending.Candidates)
}

func TestApproveCIMDClientCandidate_CreatesProduct(t *testing.T) {
	t.Parallel()
	const url = "https://new-product.example.test/client.json"
	ctx, svc, _, logs, _, id := newApprovalService(t, url)

	detail, err := svc.ApproveCIMDClientCandidate(ctx, &gen.ApproveCIMDClientCandidatePayload{
		ID:         id,
		NewProduct: &gen.AdminNewAIProductForApproval{ID: "zz-approved-new", VendorKey: "zz-approved-vendor", DisplayName: "  Approved New  "},
	})
	require.NoError(t, err)
	require.Equal(t, "approved", detail.Candidate.Status)
	require.Equal(t, "zz-approved-new", *detail.ProductID)
	require.Equal(t, "Approved New", *detail.ProductName)

	created, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: "zz-approved-new"})
	require.NoError(t, err)
	require.Nil(t, created.Category)
	require.Empty(t, created.Binaries)
	doc := documentByURL(t, created, url)
	require.True(t, doc.Enabled)
	require.NotNil(t, doc.VerifiedAt)
	requireCatalogLog(t, logs, "ai_product:create", "zz-approved-new", "")
	requireCatalogLog(t, logs, "cimd_client_candidate:approve", "zz-approved-new", doc.ID, url)
}

func TestApproveCIMDClientCandidate_NewProductUsesProductRules(t *testing.T) {
	t.Parallel()
	ctx, svc, inspector, _, product, id := newApprovalService(t, "https://rules.example.test/client.json")

	for name, tc := range map[string]struct {
		payload *gen.ApproveCIMDClientCandidatePayload
		code    oops.Code
	}{
		"bad id":      {payload: &gen.ApproveCIMDClientCandidatePayload{ID: id, NewProduct: &gen.AdminNewAIProductForApproval{ID: "Bad ID", VendorKey: "v", DisplayName: "n"}}, code: oops.CodeBadRequest},
		"built-in id": {payload: &gen.ApproveCIMDClientCandidatePayload{ID: id, NewProduct: &gen.AdminNewAIProductForApproval{ID: "claude-code", VendorKey: "v", DisplayName: "n"}}, code: oops.CodeConflict},
		"blank name":  {payload: &gen.ApproveCIMDClientCandidatePayload{ID: id, NewProduct: &gen.AdminNewAIProductForApproval{ID: "zz-ok", VendorKey: "v", DisplayName: "  "}}, code: oops.CodeBadRequest},
		"taken id":    {payload: &gen.ApproveCIMDClientCandidatePayload{ID: id, NewProduct: &gen.AdminNewAIProductForApproval{ID: product.ID, VendorKey: "v", DisplayName: "n"}}, code: oops.CodeConflict},
		"both":        {payload: &gen.ApproveCIMDClientCandidatePayload{ID: id, ProductID: new(product.ID), Revision: product.Revision, NewProduct: &gen.AdminNewAIProductForApproval{ID: "zz-ok", VendorKey: "v", DisplayName: "n"}}, code: oops.CodeBadRequest},
		"neither":     {payload: &gen.ApproveCIMDClientCandidatePayload{ID: id}, code: oops.CodeBadRequest},
		"no revision": {payload: &gen.ApproveCIMDClientCandidatePayload{ID: id, ProductID: new(product.ID)}, code: oops.CodeBadRequest},
	} {
		_, err := svc.ApproveCIMDClientCandidate(ctx, tc.payload)
		requireOopsCode(t, err, tc.code)
		_ = name
	}
	require.Equal(t, 1, inspector.callCount(), "only the taken id reached the live check")

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
}

func TestApproveCIMDClientCandidate_RefusedWhenLiveCheckFails(t *testing.T) {
	t.Parallel()
	const url = "https://refused.example.test/client.json"
	ctx, svc, inspector, logs, product, id := newApprovalService(t, url)
	inspector.result = failingInspection()

	_, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeInvalid)
	require.ErrorContains(t, err, "does not match the URL")

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	require.Empty(t, after.Documents)
	require.NotContains(t, logs.String(), "cimd_client_candidate:approve")
	require.NotContains(t, logs.String(), "does not match the URL", "the check's detail stays out of logs")
	require.NotContains(t, logs.String(), url)
	require.Contains(t, logs.String(), "cimd client candidate approval refused")
}

func TestApproveCIMDClientCandidate_UnavailableWithoutInspector(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _, product, id := newApprovalService(t, "https://no-inspector.example.test/client.json")
	svc.SetCIMDInspector(nil)

	_, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeUnavailable)
}

func TestApproveCIMDClientCandidate_AlreadyDecided(t *testing.T) {
	t.Parallel()
	ctx, svc, inspector, _, product, id := newApprovalService(t, "https://decided.example.test/client.json")

	_, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: new("noise")})
	require.NoError(t, err)

	_, err = svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "dismissed")
	require.Zero(t, inspector.callCount(), "a decided candidate is never fetched")
}

func TestApproveCIMDClientCandidate_RetryGetsApprovalBack(t *testing.T) {
	t.Parallel()
	const url = "https://retry.example.test/client.json"
	ctx, svc, inspector, logs, product, id := newApprovalService(t, url)

	first, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	again, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	require.Equal(t, first.DocumentID, again.DocumentID)
	require.Equal(t, "approved", again.Candidate.Status)
	require.Equal(t, product.ID, *again.ProductID)
	require.Equal(t, 1, inspector.callCount())
	require.Equal(t, 1, strings.Count(logs.String(), "cimd_client_candidate:approve"))

	_, err = svc.ApproveCIMDClientCandidate(asStaffSubject(ctx, "another-editor"), approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeConflict)

	other, err := svc.CreateAIProduct(ctx, &gen.CreateAIProductPayload{
		ID: "zz-approve-other", VendorKey: "zz-approve-other-vendor", DisplayName: "Other",
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	_, err = svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, other))
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestApproveCIMDClientCandidate_RefusesChangedProduct(t *testing.T) {
	t.Parallel()
	ctx, svc, _, _, product, id := newApprovalService(t, "https://stale.example.test/client.json")

	update := updateFrom(product)
	update.DisplayName = "Renamed"
	_, err := svc.UpdateAIProduct(ctx, update)
	require.NoError(t, err)

	_, err = svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeConflict)

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	require.Empty(t, after.Documents, "the refused approval rolled back its document")
}

func TestApproveCIMDClientCandidate_RefusesAddressAnotherProductHolds(t *testing.T) {
	t.Parallel()
	const url = "https://held.example.test/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)

	holder, err := svc.CreateAIProduct(ctx, &gen.CreateAIProductPayload{
		ID: "zz-holder", VendorKey: "zz-holder-vendor", DisplayName: "Holder",
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload(holder.ID, url, false))
	require.NoError(t, err)

	_, err = svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeConflict)
	require.ErrorContains(t, err, "Holder already has a CIMD with this URL")
}

func TestApproveCIMDClientCandidate_ConcurrentWithDismissOneWins(t *testing.T) {
	t.Parallel()
	const url = "https://race-approve.example.test/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)

	var approveErr, dismissErr error
	var start, done sync.WaitGroup
	start.Add(1)
	done.Go(func() {
		start.Wait()
		_, approveErr = svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	})
	done.Go(func() {
		start.Wait()
		_, dismissErr = svc.DecideCIMDClientCandidate(asStaffSubject(ctx, "dismisser"), &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: new("race")})
	})
	start.Done()
	done.Wait()

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	if approveErr == nil {
		requireOopsCode(t, dismissErr, oops.CodeConflict)
		require.Equal(t, "approved", detail.Candidate.Status)
		require.Len(t, after.Documents, 1)
	} else {
		requireOopsCode(t, approveErr, oops.CodeConflict)
		require.Equal(t, "dismissed", detail.Candidate.Status)
		require.Empty(t, after.Documents, "a refused approval leaves no document")
	}
}

func TestDeleteAIProductDocument_ReopensApprovedCandidate(t *testing.T) {
	t.Parallel()
	const url = "https://reopen.example.test/client.json"
	ctx, svc, _, logs, product, id := newApprovalService(t, url)

	approved, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)

	_, err = svc.SetAIProductDocumentEnabled(ctx, &gen.SetAIProductDocumentEnabledPayload{ID: *approved.DocumentID, Enabled: false})
	require.NoError(t, err)
	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "approved", detail.Candidate.Status, "a disabled document still covers its address")

	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: *approved.DocumentID})
	require.NoError(t, err)
	detail, err = svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
	require.Nil(t, detail.ReviewedBy)
	require.Nil(t, detail.Candidate.ReviewedAt)
	require.Nil(t, detail.DocumentID)
	require.Contains(t, logs.String(), `"cimd_client_candidate:reopen"`)
}

func TestDeleteAIProduct_ReopensApprovedCandidateUnlessCovered(t *testing.T) {
	t.Parallel()
	const url = "https://reopen-product.example.test/tools/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)

	_, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)

	// A pattern on another product still covers the address.
	cover, err := svc.CreateAIProduct(ctx, &gen.CreateAIProductPayload{
		ID: "zz-cover", VendorKey: "zz-cover-vendor", DisplayName: "Cover",
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload(cover.ID, "https://reopen-product.example.test/*/client.json", true))
	require.NoError(t, err)

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "approved", detail.Candidate.Status, "the pattern still covers it")

	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: cover.ID})
	require.NoError(t, err)
	detail, err = svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
}

func TestReverifyAIProductDocument_RecordsPassAndFailure(t *testing.T) {
	t.Parallel()
	const url = "https://reverify.example.test/client.json"
	ctx, svc, inspector, logs, product, _ := newApprovalService(t, url)

	added, err := svc.CreateAIProductDocument(ctx, newDocumentPayload(product.ID, url, false))
	require.NoError(t, err)
	doc := documentByURL(t, added, url)
	require.Nil(t, doc.VerifiedAt)

	// An unrelated bad entry blocks catalog additions, but not saving a check.
	seedAIProduct(t, svc.db, "zz-malformed", "Malformed")
	seedAIDocument(t, svc.db, "zz-malformed", "https://malformed.example.test/client.json", true, true)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload(product.ID, "https://reverify-other.example.test/client.json", false))
	require.Error(t, err, "the catalog no longer validates")

	inspector.result = failingInspection()
	failed, err := svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: doc.ID})
	require.NoError(t, err)
	require.False(t, failed.Passed)
	require.Contains(t, failed.Detail, "does not match")
	failedDoc := documentByURL(t, failed.Product, url)
	require.NotNil(t, failedDoc.VerifiedAt)
	require.Equal(t, "client_id_mismatch", *failedDoc.VerificationError)
	require.True(t, failedDoc.Enabled, "a failed check leaves the document on")
	require.Equal(t, doc.UpdatedAt, failedDoc.UpdatedAt, "a check is not an edit")
	requireCatalogLog(t, logs, "ai_product_document:reverify", product.ID, doc.ID, url)

	inspector.result = cimd.Inspection{Outcome: cimd.OutcomeUnreachable, Document: nil, HTTPStatus: 0, Reason: "", Detail: "Speakeasy could not reach the document endpoint."}
	unreachable, err := svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: doc.ID})
	require.NoError(t, err)
	require.Equal(t, "unreachable", *documentByURL(t, unreachable.Product, url).VerificationError)

	inspector.result = passingInspection("Example Client")
	passed, err := svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: doc.ID})
	require.NoError(t, err)
	require.True(t, passed.Passed)
	passedDoc := documentByURL(t, passed.Product, url)
	require.NotNil(t, passedDoc.VerifiedAt)
	require.Nil(t, passedDoc.VerificationError)

	stored, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	storedDoc := documentByURL(t, stored, url)
	require.Equal(t, passedDoc.VerifiedAt, storedDoc.VerifiedAt, "the check persisted")
	require.Nil(t, storedDoc.VerificationError)
	require.Equal(t, added.Revision, stored.Revision, "a check is not a product edit")
}

func TestReverifyAIProductDocument_RefusesPatternsAndRemovedDocuments(t *testing.T) {
	t.Parallel()
	ctx, svc, inspector, _, product, _ := newApprovalService(t, "https://reverify-refuse.example.test/client.json")

	withPattern, err := svc.CreateAIProductDocument(ctx, newDocumentPayload(product.ID, "https://reverify-refuse.example.test/*/client.json", true))
	require.NoError(t, err)
	pattern := withPattern.Documents[0]
	_, err = svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: pattern.ID})
	requireOopsCode(t, err, oops.CodeBadRequest)

	withExact, err := svc.CreateAIProductDocument(ctx, newDocumentPayload(product.ID, "https://reverify-refuse.example.test/gone.json", false))
	require.NoError(t, err)
	exact := documentByURL(t, withExact, "https://reverify-refuse.example.test/gone.json")
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: exact.ID})
	require.NoError(t, err)
	_, err = svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: exact.ID})
	requireOopsCode(t, err, oops.CodeConflict)

	_, err = svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: uuid.NewString()})
	requireOopsCode(t, err, oops.CodeNotFound)
	require.Zero(t, inspector.callCount(), "refused documents are never fetched")
}

func TestApprovedDocumentName(t *testing.T) {
	t.Parallel()
	require.Equal(t, "Queued", approvedDocumentName(" Queued ", "Served", "https://a.example.test/c.json"))
	require.Equal(t, "Served", approvedDocumentName("  ", "Served", "https://a.example.test/c.json"))
	require.Equal(t, "a.example.test", approvedDocumentName("", "", "https://a.example.test/c.json"))
}

func TestApproveCIMDClientCandidate_LinksDocumentTheProductHolds(t *testing.T) {
	t.Parallel()
	const url = "https://linked.example.test/client.json"
	ctx, svc, inspector, logs, product, id := newApprovalService(t, url)

	payload := newDocumentPayload(product.ID, url, false)
	payload.Enabled = false
	added, err := svc.CreateAIProductDocument(ctx, payload)
	require.NoError(t, err)
	existing := documentByURL(t, added, url)
	_, err = svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: existing.ID})
	require.NoError(t, err)
	inspector.result = failingInspection()
	_, err = svc.ReverifyAIProductDocument(ctx, &gen.ReverifyAIProductDocumentPayload{ID: existing.ID})
	require.NoError(t, err)
	inspector.result = passingInspection("Example Client")

	detail, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	require.Equal(t, "approved", detail.Candidate.Status)
	require.Equal(t, existing.ID, *detail.DocumentID)

	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	require.Len(t, after.Documents, 1)
	linked := after.Documents[0]
	require.False(t, linked.Enabled, "approval leaves the document's on or off state alone")
	require.Equal(t, payload.DisplayName, linked.DisplayName)
	require.NotNil(t, linked.VerifiedAt)
	require.Nil(t, linked.VerificationError, "the passing check clears the earlier failure")
	requireCatalogLog(t, logs, "cimd_client_candidate:approve", product.ID, existing.ID, url)
}

func TestApproveCIMDClientCandidate_AgainAfterProductDeleteAndRestore(t *testing.T) {
	t.Parallel()
	const url = "https://restored.example.test/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)

	first, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	_, err = svc.DeleteAIProduct(ctx, &gen.DeleteAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	reopened, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", reopened.Candidate.Status)

	restored, err := svc.RestoreAIProduct(ctx, &gen.RestoreAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	again, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, restored))
	require.NoError(t, err)
	require.Equal(t, "approved", again.Candidate.Status)
	require.Equal(t, *first.DocumentID, *again.DocumentID, "the restored document is linked again")
}

func TestApproveCIMDClientCandidate_RetryNeedsALiveDocument(t *testing.T) {
	t.Parallel()
	const url = "https://retry-gone.example.test/tools/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)

	approved, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)

	// A pattern elsewhere keeps the address covered, so the approval stays.
	cover, err := svc.CreateAIProduct(ctx, &gen.CreateAIProductPayload{
		ID: "zz-retry-cover", VendorKey: "zz-retry-cover-vendor", DisplayName: "Cover",
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)
	_, err = svc.CreateAIProductDocument(ctx, newDocumentPayload(cover.ID, "https://retry-gone.example.test/*/client.json", true))
	require.NoError(t, err)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: *approved.DocumentID})
	require.NoError(t, err)

	current, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	_, err = svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, current))
	requireOopsCode(t, err, oops.CodeConflict)
}

func TestApproveCIMDClientCandidate_ConcurrentOntoDifferentProductsOneWins(t *testing.T) {
	t.Parallel()
	const url = "https://race-products.example.test/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)
	other, err := svc.CreateAIProduct(ctx, &gen.CreateAIProductPayload{
		ID: "zz-race-other", VendorKey: "zz-race-other-vendor", DisplayName: "Race Other",
		BundleIds: []string{}, Binaries: []string{}, ConfigDirs: []string{}, ProcessNames: []string{}, ClientInfoNames: []string{},
	})
	require.NoError(t, err)

	errs := make([]error, 2)
	var start, done sync.WaitGroup
	start.Add(1)
	for i, target := range []*gen.AdminAIProduct{product, other} {
		done.Go(func() {
			start.Wait()
			_, errs[i] = svc.ApproveCIMDClientCandidate(asStaffSubject(ctx, "racer-"+target.ID), approveOnto(id, target))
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

	documents := 0
	for _, p := range []string{product.ID, other.ID} {
		got, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: p})
		require.NoError(t, err)
		documents += len(got.Documents)
	}
	require.Equal(t, 1, documents, "the losing approval left no document")
}

func TestReopen_LeavesOtherDecisionsAlone(t *testing.T) {
	t.Parallel()
	const url = "https://reopen-only.example.test/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)
	db := svc.db
	issuer := seedCandidateIssuer(t, db, "reopen-only-issuer", "")
	sightCandidate(t, db, "https://dismissed.example.test/client.json", "Dismissed", issuer, time.Now())
	sightCandidate(t, db, "https://specific.example.test/client.json", "Specific", issuer, time.Now())
	dismissed := candidateIDByURL(t, ctx, svc, "pending", "dismissed.example.test")
	specific := candidateIDByURL(t, ctx, svc, "pending", "specific.example.test")
	_, err := svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: dismissed, Decision: "dismissed", Reason: new("noise")})
	require.NoError(t, err)
	_, err = svc.DecideCIMDClientCandidate(ctx, &gen.DecideCIMDClientCandidatePayload{ID: specific, Decision: "customer_specific", Reason: nil})
	require.NoError(t, err)

	approved, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: *approved.DocumentID})
	require.NoError(t, err)

	for want, candidate := range map[string]string{"pending": id, "dismissed": dismissed, "customer_specific": specific} {
		detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: candidate})
		require.NoError(t, err)
		require.Equal(t, want, detail.Candidate.Status)
	}
}

func TestApproveCIMDClientCandidate_RefusedWhenTheReviewChangedDuringTheCheck(t *testing.T) {
	t.Parallel()
	const url = "https://in-flight.example.test/client.json"
	ctx, svc, inspector, _, product, id := newApprovalService(t, url)

	// While this approval fetches, another staff member approves and then
	// deletes the document, which returns the client to review.
	inspector.during = func() {
		first, err := svc.ApproveCIMDClientCandidate(asStaffSubject(ctx, "first-editor"), approveOnto(id, product))
		require.NoError(t, err)
		_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: *first.DocumentID})
		require.NoError(t, err)
	}

	_, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeConflict)

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	require.Len(t, after.Documents, 1)
	require.True(t, after.Documents[0].Deleted, "the deletion stands")
}

func TestApproveCIMDClientCandidate_RefusedWhenTheConfirmedDocumentIsDeletedDuringTheCheck(t *testing.T) {
	t.Parallel()
	const url = "https://confirmed-off.example.test/client.json"
	ctx, svc, inspector, _, product, id := newApprovalService(t, url)

	payload := newDocumentPayload(product.ID, url, false)
	payload.Enabled = false
	added, err := svc.CreateAIProductDocument(ctx, payload)
	require.NoError(t, err)
	existing := documentByURL(t, added, url)

	// Staff confirmed linking to the document that stays off; another staff
	// member deletes it while the check runs.
	inspector.during = func() {
		_, err := svc.DeleteAIProductDocument(asStaffSubject(ctx, "other-editor"), &gen.DeleteAIProductDocumentPayload{ID: existing.ID})
		require.NoError(t, err)
	}

	_, err = svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	requireOopsCode(t, err, oops.CodeConflict)

	detail, err := svc.GetCIMDClientCandidate(ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
	after, err := svc.GetAIProduct(ctx, &gen.GetAIProductPayload{ID: product.ID})
	require.NoError(t, err)
	require.Len(t, after.Documents, 1, "the address is not added again")
	require.True(t, after.Documents[0].Deleted, "the deletion stands")
}

func TestApproveCIMDClientCandidate_SightingDuringTheCheckDoesNotBlock(t *testing.T) {
	t.Parallel()
	const url = "https://busy.example.test/client.json"
	ctx, svc, inspector, _, product, id := newApprovalService(t, url)

	inspector.during = func() {
		issuer := seedCandidateIssuer(t, svc.db, "busy-"+uuid.NewString()[:8], "")
		sightCandidate(t, svc.db, url, "Example Client", issuer, time.Now())
	}

	detail, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	require.Equal(t, "approved", detail.Candidate.Status)
	require.Equal(t, 2, detail.Candidate.IssuerCount, "the sighting landed while the check ran")
}

func TestReopenedCandidate_ReadsAsPlainPendingAndCanBeDecidedAgain(t *testing.T) {
	t.Parallel()
	const url = "https://reopen-again.example.test/client.json"
	ctx, svc, _, _, product, id := newApprovalService(t, url)

	approved, err := svc.ApproveCIMDClientCandidate(ctx, approveOnto(id, product))
	require.NoError(t, err)
	_, err = svc.DeleteAIProductDocument(ctx, &gen.DeleteAIProductDocumentPayload{ID: *approved.DocumentID})
	require.NoError(t, err)

	pending, err := svc.ListCIMDClientCandidates(ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new("reopen-again.example.test")})
	require.NoError(t, err)
	require.Len(t, pending.Candidates, 1)
	require.Nil(t, pending.Candidates[0].ReviewedAt)

	decided, err := svc.DecideCIMDClientCandidate(asStaffSubject(ctx, "second-reviewer"), &gen.DecideCIMDClientCandidatePayload{ID: id, Decision: "dismissed", Reason: new("noise")})
	require.NoError(t, err)
	require.Equal(t, "dismissed", decided.Candidate.Status)
	require.NotNil(t, decided.Candidate.ReviewedAt)
	require.Equal(t, urn.NewPrincipal(urn.PrincipalTypeUser, "second-reviewer").String(), *decided.ReviewedBy)
	require.Nil(t, decided.DocumentID)
}
