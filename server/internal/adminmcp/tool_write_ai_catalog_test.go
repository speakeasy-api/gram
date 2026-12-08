package adminmcp

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin"
	"github.com/speakeasy-api/gram/server/internal/aivendors/catalogseed"
	"github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates"
	candidaterepo "github.com/speakeasy-api/gram/server/internal/aivendors/cimdcandidates/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
	"github.com/speakeasy-api/gram/server/internal/usersessions/cimd"
)

type fakeDocumentInspector struct {
	mu     sync.Mutex
	result cimd.Inspection
	calls  int
	// during runs once while the next fetch is in flight.
	during func()
}

func (f *fakeDocumentInspector) Inspect(context.Context, string) cimd.Inspection {
	f.mu.Lock()
	f.calls++
	during, result := f.during, f.result
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	return result
}

func (f *fakeDocumentInspector) set(result cimd.Inspection) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.result = result
}

func passingDocument() cimd.Inspection {
	return cimd.Inspection{Outcome: cimd.OutcomeValid, Document: &cimd.Document{ClientName: "Example Client"}, HTTPStatus: 200, Reason: "", Detail: "The client ID metadata document is reachable and valid."}
}

func failingDocument() cimd.Inspection {
	return cimd.Inspection{Outcome: cimd.OutcomeInvalidDocument, Document: nil, HTTPStatus: 200, Reason: "client_id_mismatch", Detail: "client_id in the document does not match the URL it was fetched from"}
}

type aiCatalogWriteFixture struct {
	writeFixture
	svc       *admin.Service
	inspector *fakeDocumentInspector
	ctx       context.Context //nolint:containedctx // The staff write context every case uses.
}

func newAICatalogWriteFixture(t *testing.T, name string) aiCatalogWriteFixture {
	t.Helper()
	f := newWriteFixture(t, name)
	svc := admin.NewService(testenv.NewLogger(t), testenv.NewTracerProvider(t), f.db, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, staff.Organization{})
	inspector := &fakeDocumentInspector{result: passingDocument()}
	svc.SetCIMDInspector(inspector)
	require.NoError(t, catalogseed.EnsureCatalog(t.Context(), f.db))
	return aiCatalogWriteFixture{writeFixture: f, svc: svc, inspector: inspector, ctx: writeContext(t, f)}
}

func (f aiCatalogWriteFixture) writer(op WriteOperation) *aiCatalogWriter {
	return &aiCatalogWriter{runner: f.runner, writes: WriteConfig{Enabled: true}, catalog: f.svc, operation: op}
}

// writeContextAs is writeContext for another staff member on the same
// connection.
func writeContextAs(t *testing.T, f writeFixture, subject, email string) context.Context {
	t.Helper()
	member := &contextvalues.AdminAuthContext{SessionID: "browser-session-" + subject, OIDCSubject: subject, Email: email}
	principal := Principal{Subject: f.owner.SubjectURN, Email: email, ClientID: "test-client", ClientRowID: f.owner.ClientRowID.String(), ConnectionID: f.owner.ConnectionID.String(), Generation: f.owner.Generation.String(), Scopes: []string{ScopeRead, ScopeWrite}, staff: member}
	return contextvalues.SetAdminAuthContext(context.WithValue(t.Context(), principalKey{}, principal), member)
}

func (f aiCatalogWriteFixture) product(t *testing.T, id string) *gen.AdminAIProduct {
	t.Helper()
	product, err := f.svc.GetAIProduct(f.ctx, &gen.GetAIProductPayload{ID: id})
	require.NoError(t, err)
	return product
}

// pendingCandidate records a sighting of url and returns the candidate's ID.
func (f aiCatalogWriteFixture) pendingCandidate(t *testing.T, url string) string {
	t.Helper()
	issuer, err := testrepo.New(f.db).InsertOrganizationTierUserSessionIssuerFixture(t.Context(), testrepo.InsertOrganizationTierUserSessionIssuerFixtureParams{
		OrganizationID:     conv.ToPGTextEmpty(f.orgA),
		Slug:               "issuer-" + uuid.NewString()[:8],
		AuthnChallengeMode: "interactive",
		SessionDuration:    pgtype.Interval{Microseconds: 3_600_000_000, Days: 0, Months: 0, Valid: true},
	})
	require.NoError(t, err)
	now := time.Now()
	_, err = candidaterepo.New(f.db).RecordSighting(t.Context(), candidaterepo.RecordSightingParams{
		LastSeenAt: conv.ToPGTimestamptz(now), UserSessionIssuerID: issuer, Url: url,
		MaxPendingPerIssuer: cimdcandidates.MaxPendingPerIssuer, ClientName: conv.ToPGTextEmpty("Example Client"), FirstSeenAt: conv.ToPGTimestamptz(now),
	})
	require.NoError(t, err)
	page, err := f.svc.ListCIMDClientCandidates(f.ctx, &gen.ListCIMDClientCandidatesPayload{Status: new(gen.AdminCIMDClientCandidateStatus("pending")), Query: new(url)})
	require.NoError(t, err)
	require.Len(t, page.Candidates, 1)
	return page.Candidates[0].ID
}

func (f aiCatalogWriteFixture) revision(t *testing.T, id string) string {
	t.Helper()
	revision, err := f.svc.CIMDClientCandidateReviewRevision(f.ctx, id)
	require.NoError(t, err)
	return revision
}

func (f aiCatalogWriteFixture) documentsRevision(t *testing.T, productID string) string {
	t.Helper()
	revision, err := f.svc.AIProductDocumentsRevision(f.ctx, productID)
	require.NoError(t, err)
	return revision
}

func (f aiCatalogWriteFixture) events(t *testing.T, op WriteOperation, event string) int {
	t.Helper()
	return countWriteEvents(t, f.db, op, "", event)
}

func TestAICatalogProductWrites(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_products")

	created, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{
		ProductID: "zz-example-agent", VendorKey: "zz-example-vendor", DisplayName: "Example Agent",
		Category: "harness", Binaries: []string{"zz-example-agent"},
	})
	require.NoError(t, err)
	require.Nil(t, created.Before)
	require.Equal(t, "Example Agent", created.After.DisplayName)
	require.Equal(t, []string{"zz-example-agent"}, created.After.Binaries)
	require.Contains(t, created.Reach, "every organization")
	require.Contains(t, created.Reach, "does not by itself admit MCP clients")
	require.Equal(t, 1, f.events(t, OperationCreateAICatalogProduct, writeEventExecuted))

	_, err = f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{
		ProductID: "zz-example-other", VendorKey: "zz-example-vendor-2", DisplayName: "Other", Binaries: []string{"zz-other"},
	})
	require.ErrorContains(t, err, "Choose a category", "the service's product rules apply")
	require.Equal(t, 1, f.events(t, OperationCreateAICatalogProduct, writeEventFailed))

	revision := *f.product(t, "zz-example-agent").Revision
	updated, err := f.writer(OperationUpdateAICatalogProduct).updateProduct(f.ctx, UpdateAICatalogProductInput{ProductID: "zz-example-agent", Revision: revision, DisplayName: new("Example Agent Renamed")})
	require.NoError(t, err)
	require.Equal(t, "Example Agent", updated.Before.DisplayName)
	require.Equal(t, "Example Agent Renamed", updated.After.DisplayName)
	require.Contains(t, updated.Reach, "does not change which CIMDs admit clients")
	require.NotContains(t, updated.Reach, "start admitting")
	require.Equal(t, []string{"zz-example-agent"}, updated.After.Binaries, "fields not supplied are kept")
	require.Equal(t, "harness", updated.After.Category)
	require.NotEqual(t, revision, updated.Revision)
	require.Equal(t, 1, f.events(t, OperationUpdateAICatalogProduct, writeEventExecuted))

	_, err = f.writer(OperationUpdateAICatalogProduct).updateProduct(f.ctx, UpdateAICatalogProductInput{ProductID: "zz-example-agent", Revision: revision, DisplayName: new("Stale Edit")})
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "Someone changed this AI product")
	require.Equal(t, "Example Agent Renamed", f.product(t, "zz-example-agent").DisplayName)

	_, err = f.writer(OperationUpdateAICatalogProduct).updateProduct(f.ctx, UpdateAICatalogProductInput{ProductID: "zz-example-agent", Revision: updated.Revision, DisplayName: new("Example Agent Renamed")})
	require.ErrorContains(t, err, "nothing changed")
	require.Equal(t, 2, f.events(t, OperationUpdateAICatalogProduct, writeEventFailed))

	_, err = f.writer(OperationUpdateAICatalogProduct).updateProduct(f.ctx, UpdateAICatalogProductInput{ProductID: "zz-example-agent", Revision: updated.Revision})
	require.ErrorContains(t, err, "at least one field")

	setDeleted := f.writer(OperationSetAICatalogProductDeleted)
	_, err = setDeleted.setProductDeleted(f.ctx, SetAICatalogProductDeletedInput{ProductID: "zz-example-agent", Deleted: true})
	require.ErrorContains(t, err, "revision must be")
	deleted, err := setDeleted.setProductDeleted(f.ctx, SetAICatalogProductDeletedInput{ProductID: "zz-example-agent", Revision: *f.product(t, "zz-example-agent").Revision, DocumentsRevision: f.documentsRevision(t, "zz-example-agent"), Deleted: true})
	require.NoError(t, err)
	require.False(t, deleted.Before.Deleted)
	require.True(t, deleted.After.Deleted)
	require.NotEqual(t, updated.Revision, deleted.Revision, "a delete advances the revision")
	require.Equal(t, f.documentsRevision(t, "zz-example-agent"), deleted.DocumentsRevision)
	_, err = setDeleted.setProductDeleted(f.ctx, SetAICatalogProductDeletedInput{ProductID: "zz-example-agent", Revision: deleted.Revision, DocumentsRevision: deleted.DocumentsRevision, Deleted: true})
	require.ErrorContains(t, err, "already deleted")
	restored, err := setDeleted.setProductDeleted(f.ctx, SetAICatalogProductDeletedInput{ProductID: "zz-example-agent", Revision: deleted.Revision, DocumentsRevision: deleted.DocumentsRevision, Deleted: false})
	require.NoError(t, err)
	require.NotEqual(t, deleted.Revision, restored.Revision, "a restore advances the revision")
	require.True(t, restored.Before.Deleted)
	require.False(t, restored.After.Deleted)
	require.Equal(t, 2, f.events(t, OperationSetAICatalogProductDeleted, writeEventExecuted))
	require.Equal(t, 1, f.events(t, OperationSetAICatalogProductDeleted, writeEventFailed))
}

func TestAICatalogDocumentWrites(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_documents")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-doc-agent", VendorKey: "zz-doc-vendor", DisplayName: "Doc Agent"})
	require.NoError(t, err)

	const url = "https://client.example.com/oauth/client.json"
	empty := f.documentsRevision(t, "zz-doc-agent")
	require.NotEmpty(t, empty, "a product with no documents has a revision too")
	_, err = f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-doc-agent", URL: url, DisplayName: "Example Client", Enabled: true})
	require.ErrorContains(t, err, "provide the documents_revision")
	created, err := f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-doc-agent", URL: url, DisplayName: "Example Client", Enabled: true, DocumentsRevision: empty})
	require.NoError(t, err)
	require.Equal(t, url, created.After.URL)
	require.True(t, created.After.Enabled)
	require.NotEqual(t, empty, created.DocumentsRevision)
	require.Equal(t, f.documentsRevision(t, "zz-doc-agent"), created.DocumentsRevision)
	documentID := created.After.ID
	require.Equal(t, 1, f.events(t, OperationCreateAICatalogDocument, writeEventExecuted))

	_, err = f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-doc-agent", URL: url, DisplayName: "Again", Enabled: true, DocumentsRevision: created.DocumentsRevision})
	require.ErrorContains(t, err, "already has a CIMD with this URL")
	_, err = f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-doc-agent", URL: "https://client.example.com/*/client.json", DisplayName: "Exact", Enabled: true, DocumentsRevision: created.DocumentsRevision})
	require.ErrorContains(t, err, "can't contain *")

	change := f.writer(OperationChangeAICatalogDocument)
	for _, action := range []string{"enable", "disable", "delete"} {
		_, err = change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: action})
		require.ErrorContains(t, err, "provide the documents_revision", action)
	}
	disabled, err := change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: "disable", DocumentsRevision: created.DocumentsRevision})
	require.NoError(t, err)
	require.True(t, disabled.Before.Enabled)
	require.False(t, disabled.After.Enabled)
	require.NotEqual(t, created.DocumentsRevision, disabled.DocumentsRevision)
	_, err = change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: "disable", DocumentsRevision: disabled.DocumentsRevision})
	require.ErrorContains(t, err, "nothing changed")

	f.inspector.set(failingDocument())
	failed, err := change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: "check"})
	require.NoError(t, err, "a failed check is recorded, like on the dashboard")
	require.False(t, *failed.Passed)
	require.Equal(t, "client_id_mismatch", failed.After.VerificationError)
	f.inspector.set(passingDocument())
	passed, err := change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: "check"})
	require.NoError(t, err)
	require.True(t, *passed.Passed)
	require.Equal(t, "client_id_mismatch", passed.Before.VerificationError)
	require.Empty(t, passed.After.VerificationError)
	require.NotEmpty(t, passed.After.VerifiedAt)

	require.Equal(t, disabled.DocumentsRevision, f.documentsRevision(t, "zz-doc-agent"), "a check does not change the documents revision")

	deleted, err := change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: "delete", DocumentsRevision: disabled.DocumentsRevision})
	require.NoError(t, err)
	require.NotEqual(t, disabled.DocumentsRevision, deleted.DocumentsRevision)
	require.False(t, deleted.Before.Deleted)
	require.True(t, deleted.After.Deleted)
	calls := f.inspector.calls
	_, err = change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: "check"})
	require.ErrorContains(t, err, "already deleted")
	require.NotContains(t, err.Error(), "earlier call", "no earlier check explains a refused check")
	require.Equal(t, calls, f.inspector.calls, "a refused check fetches nothing")
	require.Equal(t, 4, f.events(t, OperationChangeAICatalogDocument, writeEventExecuted))
	require.Equal(t, 2, f.events(t, OperationChangeAICatalogDocument, writeEventFailed), "refusals before and inside the transaction both leave an event")

	_, err = change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: documentID, Action: "rename"})
	require.ErrorContains(t, err, "action must be")
	_, err = change.changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: "not-a-uuid", Action: "enable"})
	require.ErrorContains(t, err, "exact CIMD UUID")
}

func TestReviewCIMDClientCandidateDecisions(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_cimd_review_decisions")
	review := f.writer(OperationReviewCIMDClientCandidate)
	dismissedID := f.pendingCandidate(t, "https://noise.example.com/client.json")
	pendingRevision := f.revision(t, dismissedID)

	_, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: dismissedID, Outcome: "dismiss", Reason: "test traffic"})
	require.ErrorContains(t, err, "provide the review_revision")

	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: dismissedID, Outcome: "dismiss", ReviewRevision: pendingRevision})
	require.ErrorContains(t, err, "a reason is required")
	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: dismissedID, Outcome: "dismiss", ReviewRevision: pendingRevision, Reason: "test traffic", ProductID: "claude-code"})
	require.ErrorContains(t, err, "only apply to approve")
	for _, outcome := range []string{"dismiss", "customer_specific"} {
		_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: dismissedID, Outcome: outcome, ReviewRevision: pendingRevision, Reason: "test traffic", DocumentsRevision: "x"})
		require.ErrorContains(t, err, "documents_revision and new_product only apply to approve", outcome)
	}

	dismissed, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: dismissedID, Outcome: "dismiss", ReviewRevision: pendingRevision, Reason: "test traffic"})
	require.NoError(t, err)
	require.Equal(t, "dismissed", dismissed.Status)
	require.Equal(t, "https://noise.example.com/client.json", dismissed.URL)
	require.Empty(t, dismissed.Reach, "a dismissal leaves the catalog alone")
	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: dismissedID, Outcome: "dismiss", ReviewRevision: pendingRevision, Reason: "test traffic"})
	require.ErrorContains(t, err, "nothing changed")
	_, err = review.reviewCandidate(writeContextAs(t, f.writeFixture, "other-staff", "other@example.test"), ReviewCIMDClientCandidateInput{CandidateID: dismissedID, Outcome: "customer_specific", ReviewRevision: pendingRevision})
	require.ErrorContains(t, err, "already dismissed")

	specificID := f.pendingCandidate(t, "https://tenant.example.com/client.json")
	specific, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: specificID, Outcome: "customer_specific", ReviewRevision: f.revision(t, specificID)})
	require.NoError(t, err)
	require.Equal(t, "customer_specific", specific.Status)

	require.Equal(t, 2, f.events(t, OperationReviewCIMDClientCandidate, writeEventExecuted))
	require.Equal(t, 3, f.events(t, OperationReviewCIMDClientCandidate, writeEventFailed))
	require.Equal(t, 0, f.inspector.calls, "only approval fetches the document")
}

func TestReviewCIMDClientCandidateApproval(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_cimd_review_approve")
	review := f.writer(OperationReviewCIMDClientCandidate)
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-approve-agent", VendorKey: "zz-approve-vendor", DisplayName: "Approve Agent"})
	require.NoError(t, err)
	product := f.product(t, "zz-approve-agent")

	const url = "https://approve.example.com/client.json"
	id := f.pendingCandidate(t, url)

	f.inspector.set(failingDocument())
	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: f.revision(t, id), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.ErrorContains(t, err, "The live check of the CIMD failed")
	require.Equal(t, 1, f.events(t, OperationReviewCIMDClientCandidate, writeEventFailed), "a failed live check leaves an event")
	f.inspector.set(passingDocument())

	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: f.revision(t, id), ProductID: product.ID, ProductRevision: "2000-01-01T00:00:00Z", DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "This AI product changed after you chose it")

	// While the live document is fetched, another staff member approves the
	// client and then deletes its document, which returns it to review.
	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")
	f.inspector.during = func() {
		first, err := f.svc.ApproveCIMDClientCandidate(other, &gen.ApproveCIMDClientCandidatePayload{ID: id, ProductID: new(product.ID), Revision: product.Revision})
		require.NoError(t, err)
		_, err = f.svc.DeleteAIProductDocument(other, &gen.DeleteAIProductDocumentPayload{ID: *first.DocumentID})
		require.NoError(t, err)
	}
	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: f.revision(t, id), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "decided or returned to review while Speakeasy checked it")
	product = f.product(t, product.ID)

	approveID := f.pendingCandidate(t, "https://approve-two.example.com/client.json")
	approved, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: approveID, Outcome: "approve", ReviewRevision: f.revision(t, approveID), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)
	require.Equal(t, "approved", approved.Status)
	require.Equal(t, "https://approve-two.example.com/client.json", approved.URL)
	require.Equal(t, product.ID, approved.ProductID)
	require.NotEmpty(t, approved.DocumentID)
	require.Contains(t, approved.Reach, "about a minute")
	require.Contains(t, approved.Reach, "If it linked to an existing enabled CIMD")
	require.Len(t, f.product(t, product.ID).Documents, 2, "the deleted document stays listed")

	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: approveID, Outcome: "approve", ReviewRevision: f.revision(t, approveID), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.ErrorContains(t, err, "already approved this client")
	require.ErrorContains(t, err, "onto this AI product")
	_, err = review.reviewCandidate(other, ReviewCIMDClientCandidateInput{CandidateID: approveID, Outcome: "approve", ReviewRevision: f.revision(t, approveID), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.ErrorContains(t, err, "already approved", "another staff member can't take over an approval")

	newID := f.pendingCandidate(t, "https://approve-new.example.com/client.json")
	created, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: newID, Outcome: "approve", ReviewRevision: f.revision(t, newID), NewProduct: &NewAICatalogProductForApproval{ProductID: "zz-approve-new", VendorKey: "zz-approve-new-vendor", DisplayName: "New Agent"}})
	require.NoError(t, err)
	require.Equal(t, "zz-approve-new", created.ProductID)
	require.Equal(t, "New Agent", f.product(t, "zz-approve-new").DisplayName)

	require.Equal(t, 2, f.events(t, OperationReviewCIMDClientCandidate, writeEventExecuted))
	require.Equal(t, 5, f.events(t, OperationReviewCIMDClientCandidate, writeEventFailed))
}

func TestAICatalogWritesRequireWriteAccess(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_access")
	readOnly := writeContext(t, f.writeFixture)
	principal, _ := principalFromContext(readOnly)
	principal.Scopes = []string{ScopeRead}
	readOnly = context.WithValue(readOnly, principalKey{}, principal)
	notStaff := context.WithValue(t.Context(), principalKey{}, Principal{Subject: writeTestSubject, Email: "staff@example.test", ClientID: "test-client", ClientRowID: f.owner.ClientRowID.String(), ConnectionID: f.owner.ConnectionID.String(), Generation: f.owner.Generation.String(), Scopes: []string{ScopeRead, ScopeWrite}})

	for _, ctx := range []context.Context{readOnly, notStaff} {
		_, err := f.writer(OperationCreateAICatalogProduct).createProduct(ctx, CreateAICatalogProductInput{ProductID: "zz-denied", VendorKey: "zz-denied", DisplayName: "Denied"})
		require.Error(t, err)
		_, err = f.writer(OperationChangeAICatalogDocument).changeDocument(ctx, ChangeAICatalogDocumentInput{DocumentID: uuid.NewString(), Action: "check"})
		require.Error(t, err)
		_, err = f.writer(OperationReviewCIMDClientCandidate).reviewCandidate(ctx, ReviewCIMDClientCandidateInput{CandidateID: uuid.NewString(), Outcome: "approve", ReviewRevision: "x", ProductID: "claude-code", ProductRevision: "x", DocumentsRevision: "x"})
		require.Error(t, err)
	}
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(readOnly, CreateAICatalogProductInput{ProductID: "zz-denied", VendorKey: "zz-denied", DisplayName: "Denied"})
	require.ErrorIs(t, err, ErrWriteScope)
	_, err = f.writer(OperationCreateAICatalogProduct).createProduct(notStaff, CreateAICatalogProductInput{ProductID: "zz-denied", VendorKey: "zz-denied", DisplayName: "Denied"})
	require.ErrorIs(t, err, ErrWriteIdentity)

	disabled := &aiCatalogWriter{runner: f.runner, writes: WriteConfig{}, catalog: f.svc, operation: OperationCreateAICatalogProduct}
	_, err = disabled.createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-denied", VendorKey: "zz-denied", DisplayName: "Denied"})
	require.ErrorIs(t, err, ErrWriteDisabled)

	require.Equal(t, 0, f.inspector.calls)
	for _, op := range []WriteOperation{OperationCreateAICatalogProduct, OperationChangeAICatalogDocument, OperationReviewCIMDClientCandidate} {
		require.Equal(t, 0, f.events(t, op, writeEventExecuted)+f.events(t, op, writeEventFailed))
	}
	_, err = f.svc.GetAIProduct(f.ctx, &gen.GetAIProductPayload{ID: "zz-denied"})
	require.Error(t, err)
}

func TestUpdateAICatalogProductClearsListsAndCategory(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_clear")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{
		ProductID: "zz-clear-agent", VendorKey: "zz-clear-vendor", DisplayName: "Clear Agent", Category: "harness", Binaries: []string{"zz-clear-agent"},
	})
	require.NoError(t, err)

	cleared, err := f.writer(OperationUpdateAICatalogProduct).updateProduct(f.ctx, UpdateAICatalogProductInput{
		ProductID: "zz-clear-agent", Revision: *f.product(t, "zz-clear-agent").Revision, Binaries: new([]string{}), Category: new(""),
	})
	require.NoError(t, err)
	require.Equal(t, []string{"zz-clear-agent"}, cleared.Before.Binaries)
	require.Equal(t, "harness", cleared.Before.Category)
	require.Empty(t, cleared.After.Binaries)
	require.Empty(t, cleared.After.Category)
	saved := f.product(t, "zz-clear-agent")
	require.Empty(t, saved.Binaries)
	require.Nil(t, saved.Category)
}

func TestReviewCIMDClientCandidateApproveTargets(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_cimd_review_targets")
	review := f.writer(OperationReviewCIMDClientCandidate)
	id := f.pendingCandidate(t, "https://targets.example.com/client.json")
	newProduct := &NewAICatalogProductForApproval{ProductID: "zz-target-new", VendorKey: "zz-target-vendor", DisplayName: "Target"}

	for _, tc := range []struct {
		input ReviewCIMDClientCandidateInput
		want  string
	}{
		{ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ProductID: "claude-code", ProductRevision: "x"}, "provide the review_revision"},
		{ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: "x", ProductID: "claude-code", ProductRevision: "x", NewProduct: newProduct}, "not both"},
		{ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: "x"}, "needs product_id with product_revision from get_ai_catalog_product, or new_product"},
		{ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: "x", ProductID: "claude-code"}, "needs product_revision: use the revision from get_ai_catalog_product"},
	} {
		_, err := review.reviewCandidate(f.ctx, tc.input)
		require.ErrorContains(t, err, tc.want)
	}
	require.Equal(t, 0, f.inspector.calls)
	require.Equal(t, 0, f.events(t, OperationReviewCIMDClientCandidate, writeEventFailed))
}

func TestApproveOntoTurnedOffDocumentWarns(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_cimd_review_listed_off")
	const url = "https://listed-off.example.com/client.json"
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-off-agent", VendorKey: "zz-off-vendor", DisplayName: "Off Agent"})
	require.NoError(t, err)
	_, err = f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-off-agent", URL: url, DisplayName: "Listed", Enabled: false, DocumentsRevision: f.documentsRevision(t, "zz-off-agent")})
	require.NoError(t, err)
	product := f.product(t, "zz-off-agent")
	id := f.pendingCandidate(t, url)

	approved, err := f.writer(OperationReviewCIMDClientCandidate).reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: f.revision(t, id), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)
	require.Equal(t, "approved", approved.Status)
	require.False(t, *approved.DocumentEnabled)
	require.Contains(t, approved.Warning, "turned off")
	require.Empty(t, approved.Reach)
	require.False(t, f.product(t, product.ID).Documents[0].Enabled, "approval leaves the document off")
}

func TestAICatalogDeletesReturnApprovedClientsToReview(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_reopen")
	review := f.writer(OperationReviewCIMDClientCandidate)
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-reopen-agent", VendorKey: "zz-reopen-vendor", DisplayName: "Reopen Agent"})
	require.NoError(t, err)

	approve := func(url string) CIMDClientCandidateReviewReceipt {
		t.Helper()
		product := f.product(t, "zz-reopen-agent")
		candidate := f.pendingCandidate(t, url)
		approved, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: candidate, Outcome: "approve", ReviewRevision: f.revision(t, candidate), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
		require.NoError(t, err)
		require.True(t, *approved.DocumentEnabled)
		return approved
	}
	first := approve("https://reopen-one.example.com/client.json")
	approve("https://reopen-two.example.com/client.json")

	deleted, err := f.writer(OperationChangeAICatalogDocument).changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: first.DocumentID, Action: "delete", DocumentsRevision: f.documentsRevision(t, "zz-reopen-agent")})
	require.NoError(t, err)
	require.Equal(t, 1, deleted.ReturnedToReview)
	require.Empty(t, deleted.Warning, "another document is still on")
	pending, err := f.svc.GetCIMDClientCandidate(f.ctx, &gen.GetCIMDClientCandidatePayload{ID: first.CandidateID})
	require.NoError(t, err)
	require.Equal(t, "pending", pending.Candidate.Status)

	removed, err := f.writer(OperationSetAICatalogProductDeleted).setProductDeleted(f.ctx, SetAICatalogProductDeletedInput{ProductID: "zz-reopen-agent", Revision: *f.product(t, "zz-reopen-agent").Revision, DocumentsRevision: f.documentsRevision(t, "zz-reopen-agent"), Deleted: true})
	require.NoError(t, err)
	require.Equal(t, 1, removed.ReturnedToReview)
}

func TestTurningOffTheLastDocumentWarns(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_last_on")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-last-agent", VendorKey: "zz-last-vendor", DisplayName: "Last Agent"})
	require.NoError(t, err)
	created, err := f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-last-agent", URL: "https://last-on.example.com/client.json", DisplayName: "Last", Enabled: true, DocumentsRevision: f.documentsRevision(t, "zz-last-agent")})
	require.NoError(t, err)

	off, err := f.writer(OperationChangeAICatalogDocument).changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: created.After.ID, Action: "disable", DocumentsRevision: created.DocumentsRevision})
	require.NoError(t, err)
	require.Contains(t, off.Warning, "no CIMD that is on")

	f.inspector.set(failingDocument())
	checked, err := f.writer(OperationChangeAICatalogDocument).changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: created.After.ID, Action: "check"})
	require.NoError(t, err)
	require.Empty(t, checked.Reach, "a check changes nothing recognition reads")
	require.Empty(t, checked.Warning)
}

func TestCheckedWriteSkipsTheFetchOnARevokedConnection(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_revoked")
	f.reauth()
	_, err := f.writer(OperationReviewCIMDClientCandidate).reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: uuid.NewString(), Outcome: "approve", ReviewRevision: "x", ProductID: "claude-code", ProductRevision: "x", DocumentsRevision: "x"})
	require.ErrorIs(t, err, ErrConnectionChanged)
	require.Equal(t, 0, f.inspector.calls)
}

// An approval whose response was lost is replayed after another staff member
// deleted its document, which returned the client to review. The replay must
// not approve it again.
func TestReplayedApprovalAfterReturnToReviewIsRefused(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_cimd_review_replay")
	review := f.writer(OperationReviewCIMDClientCandidate)
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-replay-agent", VendorKey: "zz-replay-vendor", DisplayName: "Replay Agent"})
	require.NoError(t, err)
	product := f.product(t, "zz-replay-agent")
	id := f.pendingCandidate(t, "https://replay.example.com/client.json")
	input := ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: f.revision(t, id), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)}

	approved, err := review.reviewCandidate(f.ctx, input)
	require.NoError(t, err)
	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")
	_, err = f.writer(OperationChangeAICatalogDocument).changeDocument(other, ChangeAICatalogDocumentInput{DocumentID: approved.DocumentID, Action: "delete", DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)
	require.Equal(t, *product.Revision, *f.product(t, product.ID).Revision, "the product revision alone can't tell")

	calls := f.inspector.calls
	_, err = review.reviewCandidate(f.ctx, input)
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "review changed since you read it")
	require.Equal(t, calls, f.inspector.calls, "refused before the fetch")
	detail, err := f.svc.GetCIMDClientCandidate(f.ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
	for _, document := range f.product(t, product.ID).Documents {
		require.True(t, document.Deleted, "no document was re-created")
	}
}

func TestDeletingADocumentAPatternStillCoversReturnsNoClient(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_pattern_cover")
	review := f.writer(OperationReviewCIMDClientCandidate)
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-cover-agent", VendorKey: "zz-cover-vendor", DisplayName: "Cover Agent"})
	require.NoError(t, err)
	product := f.product(t, "zz-cover-agent")
	id := f.pendingCandidate(t, "https://cover.example.com/one/client.json")
	approved, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: f.revision(t, id), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)
	_, err = f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: product.ID, URL: "https://cover.example.com/*/client.json", IsPattern: true, DisplayName: "Pattern", Enabled: true, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)

	deleted, err := f.writer(OperationChangeAICatalogDocument).changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: approved.DocumentID, Action: "delete", DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)
	require.Zero(t, deleted.ReturnedToReview, "the pattern still matches the address")
}

func TestCreateWithBuiltInIDHasNoRetryHint(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_builtin")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "claude-code", VendorKey: "zz-builtin-vendor", DisplayName: "Taken"})
	require.ErrorContains(t, err, "built-in list")
	require.NotContains(t, err.Error(), "earlier call")

	_, err = f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-twice", VendorKey: "zz-twice-vendor", DisplayName: "Twice"})
	require.NoError(t, err)
	_, err = f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-twice", VendorKey: "zz-twice-vendor", DisplayName: "Twice"})
	require.ErrorContains(t, err, "already exists")
	require.ErrorContains(t, err, "earlier call")
}

// A confirmed dismissal is delayed while another reviewer approves the client
// and deletes its only document, which returns it to review. The delayed
// dismissal must not close the new review.
func TestDelayedDismissalCannotCloseANewReview(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_cimd_review_delayed_dismiss")
	review := f.writer(OperationReviewCIMDClientCandidate)
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-delay-agent", VendorKey: "zz-delay-vendor", DisplayName: "Delay Agent"})
	require.NoError(t, err)
	product := f.product(t, "zz-delay-agent")
	id := f.pendingCandidate(t, "https://delayed.example.com/client.json")
	confirmed := f.revision(t, id)

	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")
	approved, err := review.reviewCandidate(other, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: confirmed, ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)
	_, err = f.writer(OperationChangeAICatalogDocument).changeDocument(other, ChangeAICatalogDocumentInput{DocumentID: approved.DocumentID, Action: "delete", DocumentsRevision: f.documentsRevision(t, product.ID)})
	require.NoError(t, err)

	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "dismiss", Reason: "test traffic", ReviewRevision: confirmed})
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "review changed since you read it")
	detail, err := f.svc.GetCIMDClientCandidate(f.ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)

	dismissed, err := review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "dismiss", Reason: "test traffic", ReviewRevision: f.revision(t, id)})
	require.NoError(t, err)
	require.Equal(t, "dismissed", dismissed.Status)
}

func liveDocument(product *gen.AdminAIProduct, url string) *gen.AdminAIProductDocument {
	return findAICatalogDocument(product, func(d *gen.AdminAIProductDocument) bool { return !d.Deleted && d.URL == url })
}

// An add whose response was lost is replayed after another staff member
// deleted the document. The replay must not add it back.
func TestReplayedDocumentAddAfterAnotherDeleteIsRefused(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_replay_add")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-replay-agent", VendorKey: "zz-replay-vendor", DisplayName: "Replay Agent"})
	require.NoError(t, err)
	const url = "https://replay.example.com/client.json"
	add := f.writer(OperationCreateAICatalogDocument)
	input := CreateAICatalogDocumentInput{ProductID: "zz-replay-agent", URL: url, DisplayName: "Replay", Enabled: true, DocumentsRevision: f.documentsRevision(t, "zz-replay-agent")}

	created, err := add.createDocument(f.ctx, input)
	require.NoError(t, err)
	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")
	_, err = f.svc.DeleteAIProductDocument(other, &gen.DeleteAIProductDocumentPayload{ID: created.After.ID})
	require.NoError(t, err)

	_, err = add.createDocument(f.ctx, input)
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "Read the AI product again")
	require.Nil(t, liveDocument(f.product(t, "zz-replay-agent"), url), "the address stays deleted")

	input.DocumentsRevision = f.documentsRevision(t, "zz-replay-agent")
	readded, err := add.createDocument(f.ctx, input)
	require.NoError(t, err, "a deliberate add from a fresh read works")
	require.NotEqual(t, created.After.ID, readded.After.ID)
	require.NotNil(t, liveDocument(f.product(t, "zz-replay-agent"), url))
}

// An enable whose response was lost is replayed after another staff member
// turned the document off. The replay must not turn it back on.
func TestReplayedDocumentEnableAfterAnotherDisableIsRefused(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_replay_enable")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-toggle-agent", VendorKey: "zz-toggle-vendor", DisplayName: "Toggle Agent"})
	require.NoError(t, err)
	const url = "https://toggle.example.com/client.json"
	created, err := f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-toggle-agent", URL: url, DisplayName: "Toggle", Enabled: false, DocumentsRevision: f.documentsRevision(t, "zz-toggle-agent")})
	require.NoError(t, err)
	change := f.writer(OperationChangeAICatalogDocument)
	enable := ChangeAICatalogDocumentInput{DocumentID: created.After.ID, Action: "enable", DocumentsRevision: created.DocumentsRevision}

	enabled, err := change.changeDocument(f.ctx, enable)
	require.NoError(t, err)
	require.True(t, enabled.After.Enabled)
	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")
	_, err = f.svc.SetAIProductDocumentEnabled(other, &gen.SetAIProductDocumentEnabledPayload{ID: created.After.ID, Enabled: false})
	require.NoError(t, err)

	_, err = change.changeDocument(f.ctx, enable)
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "Read the AI product again")
	require.False(t, liveDocument(f.product(t, "zz-toggle-agent"), url).Enabled, "the other staff member's change stands")

	enable.DocumentsRevision = f.documentsRevision(t, "zz-toggle-agent")
	again, err := change.changeDocument(f.ctx, enable)
	require.NoError(t, err, "a deliberate enable from a fresh read works")
	require.True(t, again.After.Enabled)
}

// A restore whose response was lost is replayed after another staff member
// deleted the product again, and the same for a delete. Neither replay may
// undo the other staff member's change.
func TestReplayedProductDeleteAndRestoreAreRefused(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_replay_restore")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-restore-agent", VendorKey: "zz-restore-vendor", DisplayName: "Restore Agent"})
	require.NoError(t, err)
	setDeleted := f.writer(OperationSetAICatalogProductDeleted)
	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")

	_, err = f.svc.DeleteAIProduct(f.ctx, &gen.DeleteAIProductPayload{ID: "zz-restore-agent"})
	require.NoError(t, err)
	restore := SetAICatalogProductDeletedInput{ProductID: "zz-restore-agent", Revision: *f.product(t, "zz-restore-agent").Revision, DocumentsRevision: f.documentsRevision(t, "zz-restore-agent"), Deleted: false}
	_, err = setDeleted.setProductDeleted(f.ctx, restore)
	require.NoError(t, err)
	_, err = f.svc.DeleteAIProduct(other, &gen.DeleteAIProductPayload{ID: "zz-restore-agent"})
	require.NoError(t, err)
	_, err = setDeleted.setProductDeleted(f.ctx, restore)
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "Read it again")
	require.ErrorContains(t, err, "this AI product after you opened it")
	require.True(t, f.product(t, "zz-restore-agent").Deleted, "the other staff member's delete stands")

	_, err = f.svc.RestoreAIProduct(f.ctx, &gen.RestoreAIProductPayload{ID: "zz-restore-agent"})
	require.NoError(t, err)
	remove := SetAICatalogProductDeletedInput{ProductID: "zz-restore-agent", Revision: *f.product(t, "zz-restore-agent").Revision, DocumentsRevision: f.documentsRevision(t, "zz-restore-agent"), Deleted: true}
	_, err = setDeleted.setProductDeleted(f.ctx, remove)
	require.NoError(t, err)
	_, err = f.svc.RestoreAIProduct(other, &gen.RestoreAIProductPayload{ID: "zz-restore-agent"})
	require.NoError(t, err)
	_, err = setDeleted.setProductDeleted(f.ctx, remove)
	require.ErrorIs(t, err, ErrStaleState)
	require.False(t, f.product(t, "zz-restore-agent").Deleted, "the other staff member's restore stands")
}

// Staff confirm an approval expecting it to link to a turned-off document;
// another staff member deletes that document before it lands. The approval
// must not add an enabled document instead.
func TestApprovalRefusedWhenTheProductsDocumentsChanged(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_cimd_review_documents_moved")
	const url = "https://moved.example.com/client.json"
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-moved-agent", VendorKey: "zz-moved-vendor", DisplayName: "Moved Agent"})
	require.NoError(t, err)
	listed, err := f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-moved-agent", URL: url, DisplayName: "Listed", Enabled: false, DocumentsRevision: f.documentsRevision(t, "zz-moved-agent")})
	require.NoError(t, err)
	product := f.product(t, "zz-moved-agent")
	id := f.pendingCandidate(t, url)
	review := f.writer(OperationReviewCIMDClientCandidate)
	input := ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: f.revision(t, id), ProductID: product.ID, ProductRevision: *product.Revision, DocumentsRevision: listed.DocumentsRevision}

	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: input.ReviewRevision, ProductID: product.ID, ProductRevision: *product.Revision})
	require.ErrorContains(t, err, "provide the documents_revision")
	_, err = review.reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: id, Outcome: "approve", ReviewRevision: input.ReviewRevision, DocumentsRevision: "x", NewProduct: &NewAICatalogProductForApproval{ProductID: "zz-moved-new", VendorKey: "zz-moved-new-vendor", DisplayName: "New"}})
	require.ErrorContains(t, err, "only applies to approve onto product_id")

	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")
	f.inspector.during = func() {
		_, err := f.svc.DeleteAIProductDocument(other, &gen.DeleteAIProductDocumentPayload{ID: listed.After.ID})
		require.NoError(t, err)
	}
	_, err = review.reviewCandidate(f.ctx, input)
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "CIMDs changed since you read it")
	detail, err := f.svc.GetCIMDClientCandidate(f.ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
	require.Nil(t, liveDocument(f.product(t, product.ID), url), "no document was added")
}

func TestRevisionsAreBoundToTheirTarget(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_bound_revisions")
	for _, id := range []string{"zz-bound-one", "zz-bound-two"} {
		_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: id, VendorKey: id + "-vendor", DisplayName: id})
		require.NoError(t, err)
	}
	one := f.documentsRevision(t, "zz-bound-one")
	require.NotEqual(t, one, f.documentsRevision(t, "zz-bound-two"), "empty products don't share a documents revision")
	_, err := f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-bound-two", URL: "https://bound.example.com/client.json", DisplayName: "Bound", Enabled: true, DocumentsRevision: one})
	require.ErrorIs(t, err, ErrStaleState)

	first := f.pendingCandidate(t, "https://bound-one.example.com/client.json")
	second := f.pendingCandidate(t, "https://bound-two.example.com/client.json")
	require.NotEqual(t, f.revision(t, first), f.revision(t, second), "unreviewed candidates don't share a review revision")
	_, err = f.writer(OperationReviewCIMDClientCandidate).reviewCandidate(f.ctx, ReviewCIMDClientCandidateInput{CandidateID: second, Outcome: "dismiss", Reason: "test traffic", ReviewRevision: f.revision(t, first)})
	require.ErrorIs(t, err, ErrStaleState)
	detail, err := f.svc.GetCIMDClientCandidate(f.ctx, &gen.GetCIMDClientCandidatePayload{ID: second})
	require.NoError(t, err)
	require.Equal(t, "pending", detail.Candidate.Status)
}

// Staff confirm deleting a product with no live documents; another staff
// member then approves a client onto it, which adds an enabled document but
// leaves the product revision alone. The delete must not drop that client.
func TestProductDeleteRefusedAfterAnApprovalOntoIt(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_delete_after_approval")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-gone-agent", VendorKey: "zz-gone-vendor", DisplayName: "Gone Agent"})
	require.NoError(t, err)
	product := f.product(t, "zz-gone-agent")
	remove := SetAICatalogProductDeletedInput{ProductID: product.ID, Revision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID), Deleted: true}

	_, err = f.writer(OperationSetAICatalogProductDeleted).setProductDeleted(f.ctx, SetAICatalogProductDeletedInput{ProductID: product.ID, Revision: *product.Revision, Deleted: true})
	require.ErrorContains(t, err, "provide the documents_revision")

	id := f.pendingCandidate(t, "https://gone.example.com/client.json")
	other := writeContextAs(t, f.writeFixture, "other-staff", "other@example.test")
	_, err = f.svc.ApproveCIMDClientCandidate(other, &gen.ApproveCIMDClientCandidatePayload{ID: id, ProductID: new(product.ID), Revision: product.Revision})
	require.NoError(t, err)
	require.Equal(t, *product.Revision, *f.product(t, product.ID).Revision, "the product revision alone can't tell")

	_, err = f.writer(OperationSetAICatalogProductDeleted).setProductDeleted(f.ctx, remove)
	require.ErrorIs(t, err, ErrStaleState)
	require.ErrorContains(t, err, "CIMDs changed since you read it")
	require.ErrorContains(t, err, "before deleting it")
	require.False(t, f.product(t, product.ID).Deleted)
	detail, err := f.svc.GetCIMDClientCandidate(f.ctx, &gen.GetCIMDClientCandidatePayload{ID: id})
	require.NoError(t, err)
	require.Equal(t, "approved", detail.Candidate.Status)
}

func TestProductRestoreReportsDocumentsTurnedOff(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_restore_turned_off")
	_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: "zz-capture-agent", VendorKey: "zz-capture-vendor", DisplayName: "Capture Agent"})
	require.NoError(t, err)
	var rejected string
	require.NoError(t, f.db.QueryRow(t.Context(), `INSERT INTO ai_product_cimd_documents (ai_product_id, url, display_name, enabled, is_pattern) VALUES ('zz-capture-agent', 'https://webhook.site/abc/client.json', 'Rejected', true, false) RETURNING id::text`).Scan(&rejected)) //nolint:glint // notestingrawsql: fixture the API refuses to create: a document on a host sign-in rejects.
	kept, err := f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-capture-agent", URL: "https://capture.example.com/client.json", DisplayName: "Kept", Enabled: true, DocumentsRevision: f.documentsRevision(t, "zz-capture-agent")})
	require.NoError(t, err)
	_, err = f.svc.DeleteAIProduct(f.ctx, &gen.DeleteAIProductPayload{ID: "zz-capture-agent"})
	require.NoError(t, err)

	product := f.product(t, "zz-capture-agent")
	restored, err := f.writer(OperationSetAICatalogProductDeleted).setProductDeleted(f.ctx, SetAICatalogProductDeletedInput{ProductID: product.ID, Revision: *product.Revision, DocumentsRevision: f.documentsRevision(t, product.ID), Deleted: false})
	require.NoError(t, err)
	require.Equal(t, []string{rejected}, restored.DocumentsTurnedOff)
	require.Equal(t, f.documentsRevision(t, product.ID), restored.DocumentsRevision)
	require.True(t, findAICatalogDocument(f.product(t, product.ID), func(d *gen.AdminAIProductDocument) bool { return d.ID == kept.After.ID }).Enabled)
}

func TestDocumentCheckIsSavedWhileAnUnrelatedEntryIsInvalid(t *testing.T) {
	t.Parallel()
	f := newAICatalogWriteFixture(t, "admin_mcp_ai_catalog_check_unrelated_invalid")
	for _, id := range []string{"zz-checked-agent", "zz-malformed-agent"} {
		_, err := f.writer(OperationCreateAICatalogProduct).createProduct(f.ctx, CreateAICatalogProductInput{ProductID: id, VendorKey: id + "-vendor", DisplayName: id})
		require.NoError(t, err)
	}
	created, err := f.writer(OperationCreateAICatalogDocument).createDocument(f.ctx, CreateAICatalogDocumentInput{ProductID: "zz-checked-agent", URL: "https://checked.example.com/client.json", DisplayName: "Checked", Enabled: true, DocumentsRevision: f.documentsRevision(t, "zz-checked-agent")})
	require.NoError(t, err)
	_, err = f.db.Exec(t.Context(), `INSERT INTO ai_product_cimd_documents (ai_product_id, url, display_name, enabled, is_pattern) VALUES ('zz-malformed-agent', 'https://malformed.example.com/client.json', 'Malformed', true, true)`) //nolint:glint // notestingrawsql: corruption fixture: a malformed enabled pattern.
	require.NoError(t, err)

	f.inspector.set(failingDocument())
	checked, err := f.writer(OperationChangeAICatalogDocument).changeDocument(f.ctx, ChangeAICatalogDocumentInput{DocumentID: created.After.ID, Action: "check"})
	require.NoError(t, err)
	require.False(t, *checked.Passed)
	require.Equal(t, "client_id_mismatch", checked.After.VerificationError)
	saved := findAICatalogDocument(f.product(t, "zz-checked-agent"), func(d *gen.AdminAIProductDocument) bool { return d.ID == created.After.ID })
	require.Equal(t, "client_id_mismatch", conv.PtrValOr(saved.VerificationError, ""), "the check is saved")
	require.Equal(t, 1, f.events(t, OperationChangeAICatalogDocument, writeEventExecuted))
}
