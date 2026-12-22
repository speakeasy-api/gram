// upstreamrevoke.go is the client side of RFC 7009. Speakeasy already implements the
// *server* side — internal/mcp/authnchallenge_revoke.go answers /revoke for the
// MCP clients Speakeasy issues tokens to. This file is the mirror image: telling the
// outbound authorization server that an outbound session's credentials are dead.
//
// Without it, revoking an outbound session is local-only. The row is soft-deleted
// and Speakeasy stops presenting the token, but the upstream still holds a live
// access/refresh pair that keeps working anywhere else it is presented until it
// expires on its own clock — which, for a refresh token, can be months.
//
// Everything here is best-effort by construction. The local revoke is the
// security control the caller asked for and it has already committed by the
// time any of this runs; the upstream call is an improvement on top of it, made
// against a third party Speakeasy does not own and cannot make promises about. A
// revoke that reports failure because someone else's server was slow would be
// both wrong and unactionable, so failures are logged and metered, never
// returned.
//
// A failure that a later attempt could still fix is retried: the organization's
// key could not open the stored token, the provider was unreachable or
// answered 429 or 503, Speakeasy hit an internal error, or a bulk batch ran
// out of budget before reaching the session. The removed row keeps its token,
// so the revocation is scheduled on the row and RetryFailedRevocations sends
// it again every revokeRetryDelay until it gets a final answer, the grant
// expires upstream, its client or issuer changes, the person connects again, or
// the retry window ends. A rejection the provider will
// repeat, a token that does not decrypt, or an issuer with no revocation
// endpoint is final.

package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/remotesessionmetrics"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/upstreamtokens"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// upstreamRevokeTimeout bounds one RFC 7009 POST. Deliberately tighter than
	// the refresh path's budget: a refresh has to succeed for the session to
	// keep working, so it is worth waiting on, whereas a revocation that does
	// not land costs nothing beyond the outbound token living out its natural
	// lifetime. The caller is already blocked post-commit, so the shorter the
	// better.
	upstreamRevokeTimeout = 5 * time.Second

	// bulkRevokeTimeout bounds a whole batch, however many sessions it holds.
	// Revoking every session on a client is an operator action performed from a
	// dashboard that is waiting on the response, so the batch cannot be allowed
	// to grow a deadline proportional to its size. Sessions still unattempted
	// when it expires are counted, logged and scheduled for a retry.
	bulkRevokeTimeout = 30 * time.Second

	// bulkRevokeConcurrency caps in-flight POSTs within one batch. A batch can
	// span several clients' upstream hosts, but an unbounded fan-out would
	// still read as a burst from Speakeasy against a customer's authorization server.
	bulkRevokeConcurrency = 8

	// RevokeRetryBatchSize bounds the removed grants one retry pass claims.
	// At bulkRevokeConcurrency in flight, each under upstreamRevokeTimeout,
	// a full batch finishes in well under a minute.
	RevokeRetryBatchSize = 50

	// revokeRetryDelay is how long a failed revocation waits before it is
	// tried again. Key and provider outages last minutes to hours, and the
	// organization encryption health check that resumes a suspended
	// organization runs hourly, so retrying sooner mostly fails again. One
	// minute under the retry sweep's 15-minute interval, so a retry is due by
	// the next sweep rather than just after it.
	revokeRetryDelay = 14 * time.Minute

	// revokeRetryLease keeps other retry passes off a claimed grant. It must
	// outlast a pass, which a full batch keeps under a minute; a pass that
	// dies releases its grants when the lease runs out.
	revokeRetryLease = 10 * time.Minute

	// revokeRetryWindow bounds how long after its removal a grant with no
	// stored expiry is retried. A key revoked for good or a provider gone for
	// good would otherwise keep it retrying forever, and 90 days outlasts the
	// refresh token lifetime of most providers that set one.
	revokeRetryWindow = 90 * 24 * time.Hour

	// revokeRetryMarkTimeout bounds scheduling a retry. It runs detached from
	// the revocation's own deadline, so a revocation that used its budget
	// still records that it must be retried.
	revokeRetryMarkTimeout = 5 * time.Second
)

// UpstreamRevoker pushes RFC 7009 revocations to the issuers Speakeasy holds Outbound
// Session tokens against.
//
// It is a separate type from Service rather than a set of methods on it so the
// bulk and cascade paths — which do not run inside a Goa handler — can hold one
// without dragging the whole service in, and so tests can drive it directly.
type UpstreamRevoker struct {
	logger *slog.Logger
	tracer trace.Tracer
	db     *pgxpool.Pool
	enc    *encryption.Client

	// secrets opens the secret of the client a revoked grant was issued to.
	secrets *clientsecrets.Secrets

	// tokens opens the stored token a revocation sends.
	tokens *upstreamtokens.Tokens

	// client is built once and shared by every direct-dial revocation.
	// Guardian's pooled transport is meant for exactly this: a long-lived client
	// making repeated requests to the same hosts. Even a batch spanning several
	// clients' issuers repeats each host, so the pool amortizes every repeat.
	// Constructing one per call instead would open a connection per session and
	// hold each idle until it timed out, which is the file-descriptor leak
	// PooledClient's own documentation warns against.
	client *guardian.HTTPClient

	// tunnels carries revocations for issuers bound to an MCP tunnel.
	tunnels *tunnelrouting.HTTPClient

	metrics    *remotesessionmetrics.Revoke
	assertions TokenEndpointAssertionSigner
}

func NewUpstreamRevoker(logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider, db *pgxpool.Pool, enc *encryption.Client, secrets *clientsecrets.Secrets, tokens *upstreamtokens.Tokens, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, signers ...TokenEndpointAssertionSigner) *UpstreamRevoker {
	logger = logger.With(attr.SlogComponent("remote-session-upstream-revoke"))
	var signer TokenEndpointAssertionSigner = unavailableTokenEndpointAssertionSigner{}
	if len(signers) > 0 {
		signer = signers[0]
	}
	if secrets == nil {
		secrets = clientsecrets.WithoutOrganizationEncryption(logger, db, enc)
	}
	if tokens == nil {
		tokens = upstreamtokens.WithoutOrganizationEncryption(logger, db, enc)
	}
	return &UpstreamRevoker{
		logger:     logger,
		tracer:     tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/remotesessions"),
		db:         db,
		enc:        enc,
		secrets:    secrets,
		tokens:     tokens,
		client:     noRedirectClient(policy.PooledClient()),
		tunnels:    tunnels,
		metrics:    remotesessionmetrics.NewRevoke(logger, meterProvider),
		assertions: signer,
	}
}

// RevokedCredentials is the minimum an outbound revocation needs from a session
// that has just been soft-deleted: which client the grant belongs to, and the
// stored token material.
//
// Deliberately not repo.RemoteSession. The three revoke paths return three
// different row shapes (the project handler returns the table row, the
// organization handler returns it flattened alongside the client's project id,
// and the bulk delete returns its own projection), and none of them is more
// canonical than the others. Naming the three fields the revocation actually
// reads keeps every caller honest about what it is handing over.
type RevokedCredentials struct {
	// RemoteSessionID identifies the removed session, so a failed revocation
	// can be scheduled for a retry on its row. uuid.Nil leaves a failed
	// revocation unretried.
	RemoteSessionID uuid.UUID

	// RemoteSessionClientID identifies the client whose registration and issuer
	// supply the revocation endpoint and the client authentication to use.
	RemoteSessionClientID uuid.UUID

	// OrganizationID is the session's organization, whose key opens each
	// token. A session without one has no token that can be opened.
	OrganizationID pgtype.Text

	// AccessToken is the session's stored access token copies, sent only when
	// no refresh token is stored.
	AccessToken orgencryption.Copies

	// RefreshToken is the session's stored refresh token copies, preferred
	// over the access token when present. Neither copy is set when the grant
	// never issued one or a prior invalid_grant cleared it.
	RefreshToken orgencryption.Copies
}

// revocationTokens is the token material one revocation can draw on, in the two
// forms it arrives in.
//
// Every path that revokes a tombstoned session reads the stored copies back out
// of the row it just tombstoned. The remote-login callback has no row: it holds
// a pair it exchanged upstream and could not store, and must be able to hand
// that pair over before — or instead of — sealing it.
type revocationTokens struct {
	// access and refresh are a plaintext pair that was never stored.
	access  string
	refresh string

	// stored is the tombstoned session's stored copies, opened instead of
	// access and refresh when set.
	stored *RevokedCredentials
}

// tokens adapts stored credentials to the form the revocation reads.
func (c RevokedCredentials) tokens() revocationTokens {
	return revocationTokens{access: "", refresh: "", stored: &c}
}

// revokedCredentials adapts the rows returned by a bulk soft-delete into the
// shape the revoker consumes.
func revokedCredentials(rows []repo.SoftDeleteRemoteSessionsByClientIDRow) []RevokedCredentials {
	creds := make([]RevokedCredentials, 0, len(rows))
	for _, row := range rows {
		creds = append(creds, RevokedCredentials{
			RemoteSessionID:       row.ID,
			RemoteSessionClientID: row.RemoteSessionClientID,
			OrganizationID:        row.OrganizationID,
			AccessToken:           upstreamtokens.Stored(row.AccessTokenOrgEncrypted),
			RefreshToken:          upstreamtokens.Stored(row.RefreshTokenOrgEncrypted),
		})
	}
	return creds
}

// SoftDeleteSubjectSessions retires grants proven by issuer provenance or the
// exact inbound session's stored typed choice. It returns credentials for
// best-effort outbound revocation only after the caller's transaction commits.
func (r *UpstreamRevoker) SoftDeleteSubjectSessions(ctx context.Context, tx repo.DBTX, subject urn.SessionSubject, userSessionIssuerID uuid.UUID, projectID uuid.UUID, organizationID string, inboundSessionID uuid.UUID) ([]RevokedCredentials, error) {
	return r.SoftDeleteSubjectSessionsForCredentials(ctx, tx, subject, userSessionIssuerID, projectID, organizationID, []uuid.UUID{inboundSessionID})
}

// SoftDeleteSubjectSessionsForCredentials batches the recorded choices of
// cascaded inbound sessions sharing one subject and issuer.
func (r *UpstreamRevoker) SoftDeleteSubjectSessionsForCredentials(ctx context.Context, tx repo.DBTX, subject urn.SessionSubject, userSessionIssuerID uuid.UUID, projectID uuid.UUID, organizationID string, inboundSessionIDs []uuid.UUID) ([]RevokedCredentials, error) {
	return r.softDeleteSubjectSessions(ctx, tx, subject, userSessionIssuerID, projectID, organizationID, inboundSessionIDs, pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, false)
}

// SoftDeleteAgentSubjectSessions uses the persisted inbound session deletion time
// to retry only the original grants after a failed post-commit cache push.
// Ordinary session revocation must use SoftDeleteSubjectSessions instead.
func (r *UpstreamRevoker) SoftDeleteAgentSubjectSessions(ctx context.Context, tx repo.DBTX, subject urn.SessionSubject, userSessionIssuerID uuid.UUID, projectID uuid.UUID, organizationID string, inboundSessionID uuid.UUID, revokedAt pgtype.Timestamptz, alreadyRevoked bool) ([]RevokedCredentials, error) {
	if !revokedAt.Valid {
		return nil, errors.New("agent session revocation boundary is required")
	}
	return r.softDeleteSubjectSessions(ctx, tx, subject, userSessionIssuerID, projectID, organizationID, []uuid.UUID{inboundSessionID}, revokedAt, alreadyRevoked)
}

func (r *UpstreamRevoker) softDeleteSubjectSessions(ctx context.Context, tx repo.DBTX, subject urn.SessionSubject, userSessionIssuerID uuid.UUID, projectID uuid.UUID, organizationID string, inboundSessionIDs []uuid.UUID, revokedAt pgtype.Timestamptz, alreadyRevoked bool) ([]RevokedCredentials, error) {
	rows, err := repo.New(tx).SoftDeleteRemoteSessionsBySubjectAndUserSessionIssuer(ctx, repo.SoftDeleteRemoteSessionsBySubjectAndUserSessionIssuerParams{
		EndedReason:          EndedReasonSignInEnded.stored(),
		SubjectUrn:           subject,
		UserSessionIssuerID:  userSessionIssuerID,
		ProjectID:            projectID,
		OrganizationID:       organizationID,
		RevokedAt:            revokedAt,
		AlreadyRevoked:       alreadyRevoked,
		DownstreamSessionIds: inboundSessionIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("soft delete outbound sessions for subject: %w", err)
	}

	creds := make([]RevokedCredentials, 0, len(rows))
	for _, row := range rows {
		creds = append(creds, RevokedCredentials{
			RemoteSessionID:       row.ID,
			RemoteSessionClientID: row.RemoteSessionClientID,
			OrganizationID:        row.OrganizationID,
			AccessToken:           upstreamtokens.Stored(row.AccessTokenOrgEncrypted),
			RefreshToken:          upstreamtokens.Stored(row.RefreshTokenOrgEncrypted),
		})
	}
	return creds, nil
}

// RetireDeletedUserSessionIssuer requires the caller's deleted issuer row lock.
// It retires explicit attachment and grant targets without unlinking an FK parent.
func (r *UpstreamRevoker) RetireDeletedUserSessionIssuer(ctx context.Context, tx repo.DBTX, userSessionIssuerID uuid.UUID, projectID uuid.UUID, organizationID string) ([]RevokedCredentials, error) {
	q := repo.New(tx)
	if _, err := q.LockRemoteSessionClientsForIssuerRetirement(ctx, repo.LockRemoteSessionClientsForIssuerRetirementParams{UserSessionIssuerID: userSessionIssuerID, ProjectID: projectID, OrganizationID: organizationID}); err != nil {
		return nil, fmt.Errorf("lock registrations for issuer retirement: %w", err)
	}
	if err := q.RetirePrincipalAttachmentsForDeletedIssuer(ctx, repo.RetirePrincipalAttachmentsForDeletedIssuerParams{
		UserSessionIssuerID: userSessionIssuerID, OrganizationID: organizationID,
	}); err != nil {
		return nil, fmt.Errorf("retire attachments for deleted issuer: %w", err)
	}
	rows, err := q.RetireOrphanedGrantsForDeletedIssuer(ctx, repo.RetireOrphanedGrantsForDeletedIssuerParams{
		EndedReason: EndedReasonIssuerDeleted.stored(), UserSessionIssuerID: userSessionIssuerID, ProjectID: projectID, OrganizationID: organizationID,
	})
	if err != nil {
		return nil, fmt.Errorf("retire orphaned grants for deleted issuer: %w", err)
	}
	var creds []RevokedCredentials
	for _, row := range rows {
		creds = append(creds, RevokedCredentials{
			RemoteSessionID:       row.ID,
			RemoteSessionClientID: row.RemoteSessionClientID,
			OrganizationID:        row.OrganizationID,
			AccessToken:           upstreamtokens.Stored(row.AccessTokenOrgEncrypted),
			RefreshToken:          upstreamtokens.Stored(row.RefreshTokenOrgEncrypted),
		})
	}
	return creds, nil
}

// RevokeDetached runs the outbound revocation for an already-soft-deleted
// session, off the caller's cancellation and under its own deadline.
//
// Call it *after* the local transaction commits. Two reasons, and both are
// load-bearing:
//
//   - The POST is a network round trip to a third party. Running it inside the
//     transaction would hold a pooled connection open for its duration, and a
//     rollback would then leave a live local session whose outbound token Speakeasy
//     had already asked to have destroyed.
//   - The row is already committed as deleted, so a caller that disconnects
//     between the commit and this call must not take the revocation with it.
//     context.WithoutCancel is what keeps a closed browser tab from leaving the
//     outbound token live.
//
// Same shape as the post-commit jti push in internal/usersessions, with one
// deliberate difference: that one returns an error when the push fails, because
// a still-valid Speakeasy-issued JWT is Speakeasy's own security control failing. Here the
// dependency is someone else's authorization server, so the result is recorded
// and the caller is told nothing.
func (r *UpstreamRevoker) RevokeDetached(ctx context.Context, cred RevokedCredentials) {
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamRevokeTimeout)
	defer cancel()

	if r.revoke(revokeCtx, cred.RemoteSessionClientID, nil, cred.tokens(), notRetrying) {
		r.scheduleRetries(ctx, cred.RemoteSessionClientID, nil, []uuid.UUID{cred.RemoteSessionID})
	}
}

// RevokeUnstoredDetached is RevokeDetached for a pair Speakeasy exchanged upstream
// and never stored, so it is handed the plaintext directly rather than reading
// ciphertext back out of a row.
//
// The remote-login callback's only defense against stranding a live grant. From
// the moment the code is exchanged the pair exists upstream, and any path out
// that does not commit a row leaves it live and addressable by nobody: no local
// row means no revoke path can ever find it again. That includes failing to
// encrypt it, which is why this takes the tokens in the clear — at that point
// the ciphertext the stored form wants does not exist.
func (r *UpstreamRevoker) RevokeUnstoredDetached(ctx context.Context, clientID uuid.UUID, accessToken string, refreshToken string) {
	revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), upstreamRevokeTimeout)
	defer cancel()

	// No row records the grant, so a failure has nowhere to schedule a retry.
	_ = r.revoke(revokeCtx, clientID, nil, revocationTokens{access: accessToken, refresh: refreshToken, stored: nil}, notRetrying)
}

// RevokeAllDetached runs outbound revocations for a batch of sessions that have
// already been soft-deleted together — every session on a client (operator
// revoke or client delete), or every session across the clients one issuer
// deletion orphaned, which may span several upstream hosts.
//
// Post-commit and off the caller's cancellation for the same reasons as
// RevokeDetached. Two bounds on top of that, because a batch is unbounded in a
// way a single revoke is not:
//
//   - bulkRevokeConcurrency in flight at once. A batch can span multiple
//     clients' hosts, so the cap bounds the total fan-out, not one host's.
//   - bulkRevokeTimeout across the whole batch, with each session still holding
//     its own upstreamRevokeTimeout inside it. Without the per-session bound one
//     unresponsive upstream would hold a concurrency slot for the entire batch
//     budget and starve the sessions behind it.
//
// A batch that exhausts the budget leaves its remainder unattempted. Those are
// counted, logged, and metered as dropped rather than passed off as done: the
// local revoke is complete either way, but an operator reading "revoked" should
// not have to guess whether the upstream heard about it.
func (r *UpstreamRevoker) RevokeAllDetached(ctx context.Context, creds []RevokedCredentials) {
	r.revokeAll(ctx, creds, nil)
}

// IssuingClientAuth is how a client authenticated before an edit replaced it.
// Revocation has to authenticate as the client the tokens were issued to, and
// by the time it runs post-commit the row already holds the new values.
type IssuingClientAuth struct {
	ClientID                        string
	ClientSecretEncrypted           pgtype.Text
	ClientSecretOrgEncrypted        pgtype.Text
	TokenEndpointAuthMethod         pgtype.Text
	TokenEndpointAuthAudienceFormat pgtype.Text
	JsonWebKeySetID                 uuid.NullUUID
}

func issuingClientAuth(client repo.RemoteSessionClient) IssuingClientAuth {
	return IssuingClientAuth{
		ClientID:                        client.ClientID,
		ClientSecretEncrypted:           client.ClientSecretEncrypted,
		ClientSecretOrgEncrypted:        client.ClientSecretOrgEncrypted,
		TokenEndpointAuthMethod:         client.TokenEndpointAuthMethod,
		TokenEndpointAuthAudienceFormat: client.TokenEndpointAuthAudienceFormat,
		JsonWebKeySetID:                 client.JsonWebKeySetID,
	}
}

// RevokeAllIssuedToDetached is RevokeAllDetached for sessions whose client was
// edited in the same transaction that tombstoned them: it authenticates with
// the client's configuration from before the edit.
func (r *UpstreamRevoker) RevokeAllIssuedToDetached(ctx context.Context, creds []RevokedCredentials, issuedTo IssuingClientAuth) {
	r.revokeAll(ctx, creds, &issuedTo)
}

func (r *UpstreamRevoker) revokeAll(ctx context.Context, creds []RevokedCredentials, issuedTo *IssuingClientAuth) {
	if len(creds) == 0 {
		return
	}

	batchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bulkRevokeTimeout)
	defer cancel()

	// Parents the per-session spans, so a batch reads as one unit in a trace
	// rather than as a scatter of unrelated POSTs, and so the wall-clock the
	// caller is blocked for is attributable to the batch rather than inferred
	// from the widest child.
	batchCtx, span := r.tracer.Start(batchCtx, "remote_session.upstream_revoke_batch")
	defer span.End()
	span.SetAttributes(attr.OAuthProviderCount(len(creds)))

	// A plain Group rather than errgroup.WithContext: revoke never returns an
	// error (it records outcomes instead), so there is no first-error to
	// propagate and cancelling siblings on one failure would be wrong here —
	// each session's revocation is independent of the others.
	group := &errgroup.Group{}
	group.SetLimit(bulkRevokeConcurrency)

	var attempted atomic.Int64
	reached := make([]bool, len(creds))
	for i, cred := range creds {
		group.Go(func() error {
			if batchCtx.Err() != nil {
				return nil
			}
			attempted.Add(1)
			reached[i] = true

			revokeCtx, cancelOne := context.WithTimeout(batchCtx, upstreamRevokeTimeout)
			defer cancelOne()

			if r.revoke(revokeCtx, cred.RemoteSessionClientID, issuedTo, cred.tokens(), notRetrying) {
				r.scheduleRetries(ctx, cred.RemoteSessionClientID, issuedTo, []uuid.UUID{cred.RemoteSessionID})
			}
			return nil
		})
	}
	_ = group.Wait()

	dropped := len(creds) - int(attempted.Load())
	if dropped <= 0 {
		return
	}

	// Attribution is best-effort: a batch can span clients, log the first.
	r.logger.WarnContext(ctx, "upstream revoke: batch budget exhausted before every session was attempted",
		attr.SlogRemoteSessionClientID(creds[0].RemoteSessionClientID.String()),
		attr.SlogRemoteSessionRevokeDroppedCount(dropped),
	)
	span.SetAttributes(attr.RemoteSessionRevokeDroppedCount(dropped))
	for range dropped {
		r.metrics.Record(ctx, "", remotesessionmetrics.RevokeOutcomeDropped)
	}

	// Nothing was sent for these, so each is retried like any other failure.
	// A batch issued to an edited client holds one client's sessions.
	unreached := make([]uuid.UUID, 0, dropped)
	for i, cred := range creds {
		if !reached[i] {
			unreached = append(unreached, cred.RemoteSessionID)
		}
	}
	r.scheduleRetries(ctx, creds[0].RemoteSessionClientID, issuedTo, unreached)
}

// notRetrying is the removal time of an attempt that is not a retry.
var notRetrying = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}

// revoke performs the whole sequence for one session and reports exactly one
// outcome, on both a span and the metric. Split from RevokeDetached so the bulk
// path can drive it directly under the batch's own budget and concurrency
// limit.
//
// It reports whether a later attempt could still revoke the grant; recording
// that on the removed row is the caller's. A retry passes when the grant was
// removed as removedAt, and any other attempt passes notRetrying.
func (r *UpstreamRevoker) revoke(ctx context.Context, clientID uuid.UUID, issuedTo *IssuingClientAuth, tokens revocationTokens, removedAt pgtype.Timestamptz) bool {
	ctx, span := r.tracer.Start(ctx, "remote_session.upstream_revoke")
	defer span.End()

	issuerURL, outcome, retry := r.revokeOnce(ctx, clientID, issuedTo, tokens, removedAt)

	// Reported in one place so the span and the metric can never disagree about
	// how a revocation ended. Without a span the revocation is only visible in a
	// trace as a bare HTTP POST, which is indistinguishable from a token
	// exchange whenever an issuer advertises one URL for both endpoints.
	span.SetAttributes(attr.OAuthIssuer(issuerURL), attr.Outcome(outcome))
	r.metrics.Record(ctx, issuerURL, outcome)

	return retry
}

// retryableRejection reports whether a provider's non-2xx answer asks to be
// tried again: 429, or 503 as RFC 7009 §2.2.1 says a client SHOULD retry. Any
// other answer is final.
func retryableRejection(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests || statusCode == http.StatusServiceUnavailable
}

// scheduleRetries records on removed rows that their revocations must be
// tried again. A retry authenticates as the client as stored when it runs, so
// nothing is scheduled without a row, or for grants issued to credentials an
// edit replaced: those exist only in the caller's memory, and a retry would
// authenticate as the wrong client.
func (r *UpstreamRevoker) scheduleRetries(ctx context.Context, clientID uuid.UUID, issuedTo *IssuingClientAuth, sessionIDs []uuid.UUID) {
	logger := r.logger.With(attr.SlogRemoteSessionClientID(clientID.String()))

	ids := make([]uuid.UUID, 0, len(sessionIDs))
	for _, id := range sessionIDs {
		if id != uuid.Nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}

	markCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeRetryMarkTimeout)
	defer cancel()

	if issuedTo != nil && !r.storedClientAuthenticatesAs(markCtx, clientID, *issuedTo) {
		logger.ErrorContext(ctx, "upstream revoke: not retrying grants issued to credentials an edit replaced; the outbound grants stay live until they expire",
			attr.SlogValueInt(len(ids)),
		)
		return
	}

	if err := repo.New(r.db).ScheduleRemoteSessionRevocationRetries(markCtx, repo.ScheduleRemoteSessionRevocationRetriesParams{
		DelaySeconds: revokeRetryDelay.Seconds(),
		Ids:          ids,
	}); err != nil {
		logger.ErrorContext(ctx, "upstream revoke: could not schedule retries; the outbound grants stay live until they expire",
			attr.SlogValueInt(len(ids)),
			attr.SlogError(err),
		)
	}
}

// storedClientAuthenticatesAs reports whether the client as stored now
// authenticates with the credentials a grant was issued to, such as after an
// edit that changed only session limits. A re-sealed secret reads as changed,
// which only costs a retry, never a wrong one.
func (r *UpstreamRevoker) storedClientAuthenticatesAs(ctx context.Context, clientID uuid.UUID, issuedTo IssuingClientAuth) bool {
	client, err := repo.New(r.db).GetRemoteSessionClientRevocationTargetByID(ctx, clientID)
	if err != nil {
		return false
	}

	return client.ExternalClientID == issuedTo.ClientID &&
		client.ClientSecretEncrypted == issuedTo.ClientSecretEncrypted &&
		client.ClientSecretOrgEncrypted == issuedTo.ClientSecretOrgEncrypted &&
		client.TokenEndpointAuthMethod == issuedTo.TokenEndpointAuthMethod &&
		client.TokenEndpointAuthAudienceFormat == issuedTo.TokenEndpointAuthAudienceFormat &&
		client.JsonWebKeySetID == issuedTo.JsonWebKeySetID
}

// RetryFailedRevocations sends the upstream revocations that failed in a way
// a later attempt could fix, for one batch of removed grants, and reports how
// many it claimed.
//
// It first stops retrying grants that have expired upstream, were removed
// longer ago than the retry window, or whose subject has connected again,
// whatever their organization key's state, so a key or provider gone for good
// cannot leave retries pending forever. It then claims due grants whose
// organization is not suspended, since its key could not open their tokens,
// and revokes them. A final outcome ends the retry; another retryable failure
// schedules the next attempt.
func (r *UpstreamRevoker) RetryFailedRevocations(ctx context.Context) (int, error) {
	q := repo.New(r.db)

	abandoned, err := q.AbandonRemoteSessionRevocationRetries(ctx, revokeRetryWindow.Seconds())
	if err != nil {
		return 0, fmt.Errorf("abandon upstream revoke retries: %w", err)
	}
	for _, row := range abandoned {
		r.logger.WarnContext(ctx, "upstream revoke: stopped retrying; the outbound grant has expired, the subject connected again, or the retry window ended",
			attr.SlogRemoteSessionID(row.ID.String()),
			attr.SlogRemoteSessionClientID(row.RemoteSessionClientID.String()),
			attr.SlogOrganizationID(row.OrganizationID.String),
		)
		r.metrics.Record(ctx, "", remotesessionmetrics.RevokeOutcomeAbandoned)
	}

	claimed, err := q.ClaimDueRemoteSessionRevocationRetries(ctx, repo.ClaimDueRemoteSessionRevocationRetriesParams{
		LeaseSeconds: revokeRetryLease.Seconds(),
		BatchSize:    RevokeRetryBatchSize,
	})
	if err != nil {
		return 0, fmt.Errorf("claim due upstream revoke retries: %w", err)
	}

	group := &errgroup.Group{}
	group.SetLimit(bulkRevokeConcurrency)
	for _, row := range claimed {
		group.Go(func() error {
			// Past the activity's deadline the rest stay leased and are
			// claimed again once the lease runs out.
			if ctx.Err() != nil {
				return nil
			}

			revokeCtx, cancel := context.WithTimeout(ctx, upstreamRevokeTimeout)
			defer cancel()

			cred := RevokedCredentials{
				RemoteSessionID:       row.ID,
				RemoteSessionClientID: row.RemoteSessionClientID,
				OrganizationID:        row.OrganizationID,
				AccessToken:           upstreamtokens.Stored(row.AccessTokenOrgEncrypted),
				RefreshToken:          upstreamtokens.Stored(row.RefreshTokenOrgEncrypted),
			}
			if row.RefreshExpiresAt.Valid && !row.RefreshExpiresAt.Time.After(time.Now()) {
				// The refresh token is dead, but the access token still works.
				none := pgtype.Text{String: "", Valid: false}
				cred.RefreshToken = upstreamtokens.Stored(none)
			}

			var retry bool
			reconnected, err := q.RemovedRemoteSessionReconnected(revokeCtx, row.ID)
			switch {
			case err != nil:
				// Sending could end a new connection, so wait for the next pass.
				r.logger.ErrorContext(ctx, "upstream revoke: could not check for a new connection before a retry",
					attr.SlogRemoteSessionID(row.ID.String()),
					attr.SlogError(err),
				)
				retry = true
			case reconnected:
				r.logger.WarnContext(ctx, "upstream revoke: stopped retrying; the subject connected again",
					attr.SlogRemoteSessionID(row.ID.String()),
					attr.SlogRemoteSessionClientID(row.RemoteSessionClientID.String()),
				)
				r.metrics.Record(ctx, "", remotesessionmetrics.RevokeOutcomeAbandoned)
			default:
				retry = r.revoke(revokeCtx, cred.RemoteSessionClientID, nil, cred.tokens(), row.DeletedAt)
			}

			finishCtx, cancelFinish := context.WithTimeout(context.WithoutCancel(ctx), revokeRetryMarkTimeout)
			defer cancelFinish()

			if err := q.FinishRemoteSessionRevocationRetry(finishCtx, repo.FinishRemoteSessionRevocationRetryParams{
				Retry:        retry,
				DelaySeconds: revokeRetryDelay.Seconds(),
				ID:           row.ID,
				Lease:        row.RevocationRetryAt,
			}); err != nil {
				// The lease runs out and the grant is retried once more,
				// which RFC 7009 makes harmless.
				r.logger.ErrorContext(ctx, "upstream revoke: could not settle a retry",
					attr.SlogRemoteSessionID(row.ID.String()),
					attr.SlogError(err),
				)
			}
			return nil
		})
	}
	_ = group.Wait()

	return len(claimed), nil
}

// revokeOnce runs the sequence and reports where it stopped, and whether a
// later attempt could still revoke the grant: the key or the provider was
// unavailable, the provider asked to be retried, or a transient internal
// failure such as a database error. Configuration that stays wrong until
// someone changes it is not retried.
//
// A retry, which passes when the grant was removed, stops when the client or
// its issuer has changed since: the stored endpoint may now belong to another
// provider, which must never receive the token. Both rows' updated_at move for
// harmless edits and metadata refreshes too, which only costs the retry.
//
// The returned issuer URL attributes the outcome, and is empty when the
// revocation failed before any issuer could be identified.
func (r *UpstreamRevoker) revokeOnce(ctx context.Context, clientID uuid.UUID, issuedTo *IssuingClientAuth, tokens revocationTokens, removedAt pgtype.Timestamptz) (issuerURL string, outcome remotesessionmetrics.RevokeOutcome, retry bool) {
	logger := r.logger.With(
		attr.SlogRemoteSessionClientID(clientID.String()),
	)

	client, err := repo.New(r.db).GetRemoteSessionClientRevocationTargetByID(ctx, clientID)
	if err != nil {
		// The lookup tolerates soft-deleted clients and issuers, so no rows means
		// the row is gone outright — a hard delete racing the revoke. Nothing is
		// addressable without it and nothing is recoverable.
		if errors.Is(err, pgx.ErrNoRows) {
			return "", remotesessionmetrics.RevokeOutcomeSkipped, false
		}
		logger.WarnContext(ctx, "upstream revoke: could not load client", attr.SlogError(err))
		return "", remotesessionmetrics.RevokeOutcomeInternal, true
	}

	if issuedTo != nil {
		client.ExternalClientID = issuedTo.ClientID
		client.ClientSecretEncrypted = issuedTo.ClientSecretEncrypted
		client.ClientSecretOrgEncrypted = issuedTo.ClientSecretOrgEncrypted
		client.TokenEndpointAuthMethod = issuedTo.TokenEndpointAuthMethod
		client.TokenEndpointAuthAudienceFormat = issuedTo.TokenEndpointAuthAudienceFormat
		client.JsonWebKeySetID = issuedTo.JsonWebKeySetID
	}

	logger = logger.With(
		attr.SlogOAuthIssuer(client.IssuerUrl),
		attr.SlogRemoteSessionIssuerID(client.RemoteSessionIssuerID.String()),
	)

	if removedAt.Valid && (client.ClientUpdatedAt.Time.After(removedAt.Time) || client.IssuerUpdatedAt.Time.After(removedAt.Time)) {
		logger.WarnContext(ctx, "upstream revoke: stopped retrying; the client or its issuer changed after the grant was removed")
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeAbandoned, false
	}

	// Most upstreams advertise no revocation_endpoint, so this is the common
	// path and must not log.
	endpoint := ""
	if client.RevocationEndpoint.Valid {
		endpoint = client.RevocationEndpoint.String
	}
	if endpoint == "" {
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeSkipped, false
	}

	// Configuration stays wrong until someone changes it, so a retry would
	// fail the same way.
	if !usableUpstreamEndpoint(ctx, logger, "revocation", endpoint) {
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeInternal, false
	}

	token, hint, skipped := r.tokenToRevoke(ctx, tokens)
	if skipped != "" {
		// There was no token at all, a stored one could not be decrypted, or
		// the organization's key could not open it right now. None is the
		// upstream's fault, and tokenToRevoke has already logged a stored
		// token it could not open. Only a token that could not be opened
		// right now is worth another attempt.
		return client.IssuerUrl, skipped, skipped != remotesessionmetrics.RevokeOutcomeSkipped
	}

	var clientSecret string
	if stored := clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted); clientsecrets.Has(stored) && client.TokenEndpointAuthMethod.String != string(TokenEndpointAuthMethodPrivateKeyJWT) {
		clientSecret, err = r.secrets.Open(ctx, nil, clientsecrets.OwnerOf(client.ClientOrganizationID, uuid.NullUUID{UUID: uuid.Nil, Valid: false}), stored)
		if err != nil {
			// A key that cannot open the secret right now blocks the
			// revocation just like one that cannot open the token.
			if !orgencryption.IsUnreadable(err) && orgencryption.IsKeyProblem(err) {
				logger.ErrorContext(ctx, "upstream revoke: organization key could not open the client secret right now; the outbound grant stays live until a retry revokes it or it expires", attr.SlogError(err))
				return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeKeyUnavailable, true
			}
			// A secret that does not decrypt stays that way; anything else,
			// such as a database failure, can clear.
			logger.WarnContext(ctx, "upstream revoke: client secret could not be read", attr.SlogError(err))
			return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeInternal, !orgencryption.IsUnreadable(err)
		}
	}

	// RFC 7009 §2.1: the revocation endpoint authenticates the client the same
	// way the token endpoint does, so this reuses the token path's resolution
	// and request builder rather than duplicating the credential-placement rules
	// (and their upstream-specific fixes) for a second endpoint.
	authMethod, err := ResolveTokenEndpointAuthMethod(client.TokenEndpointAuthMethod.String, clientSecret)
	if err != nil {
		logger.WarnContext(ctx, "upstream revoke: client auth configuration is invalid", attr.SlogError(err))
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeInternal, false
	}
	assertionAudience := ""
	if authMethod == TokenEndpointAuthMethodPrivateKeyJWT {
		assertionAudience, err = ResolveTokenEndpointAuthAudience(
			client.TokenEndpointAuthAudienceFormat.String,
			clientAssertionIssuer(client.IssuerMetadata, client.IssuerUrl),
			conv.FromPGTextOrEmpty[string](client.TokenEndpoint),
		)
		if err != nil {
			logger.WarnContext(ctx, "upstream revoke: client assertion audience is invalid", attr.SlogError(err))
			return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeInternal, false
		}
	}

	form := url.Values{}
	form.Set("token", token)
	form.Set("token_type_hint", hint)

	req, err := NewTokenEndpointRequest(ctx, endpoint, form, TokenEndpointClientAuth{
		Method:                authMethod,
		RemoteSessionClientID: clientID,
		OrganizationID:        client.ClientOrganizationID.String,
		JSONWebKeySetID:       client.JsonWebKeySetID.UUID,
		ClientID:              client.ExternalClientID,
		ClientSecret:          clientSecret,
		AssertionAudience:     assertionAudience,
		AssertionSigner:       r.assertions,
	})
	if err != nil {
		// Building can sign a client assertion, whose signing key can be
		// briefly unavailable. A missing signer or key is configuration.
		logger.WarnContext(ctx, "upstream revoke: could not build request", attr.SlogError(err))
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeInternal, !clientAssertionUnconfigured(err)
	}

	var headers issuerHeaders
	if !client.TunneledMcpServerID.Valid {
		headers, err = loadRevocationHeaders(ctx, r.db, r.secrets, client.RemoteSessionIssuerID)
		if err != nil {
			// Without its headers the provider would refuse the request for
			// good, so it is never sent without them. A key that cannot open
			// them right now is retried like one that cannot open the secret.
			if !orgencryption.IsUnreadable(err) && orgencryption.IsKeyProblem(err) {
				logger.ErrorContext(ctx, "upstream revoke: organization key could not open the issuer headers right now; the outbound grant stays live until a retry revokes it or it expires", attr.SlogError(err))
				return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeKeyUnavailable, true
			}
			logger.WarnContext(ctx, "upstream revoke: could not load issuer headers", attr.SlogError(err))
			return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeInternal, !orgencryption.IsUnreadable(err)
		}
	}

	doer, err := upstreamHTTPDoer(r.client, r.tunnels, client.TunneledMcpServerID, headers)
	if err != nil {
		// Only a deployment with no tunnel transport fails here. A tunnel that
		// is down fails the request below instead, and is retried.
		logger.WarnContext(ctx, "upstream revoke: no transport to the identity provider", attr.SlogError(err))
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeUnreachable, false
	}

	resp, err := doer.Do(req)
	if err != nil {
		logger.WarnContext(ctx, "upstream revoke: identity provider unreachable",
			attr.SlogOAuthGrant(hint),
			attr.SlogError(err),
		)
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeUnreachable, true
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	// Drained and discarded. RFC 7009 §2.2 specifies an empty body on success,
	// and an error body has no field Speakeasy acts on — but the read still has to
	// happen for the connection to return to the pool.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))

	if resp.StatusCode/100 != 2 {
		// Not escalated beyond a warning even for a 5xx: paging on another
		// operator's authorization server having a bad minute is not
		// actionable for Speakeasy. A 429 or 503 is retried (RFC 7009 §2.2.1
		// says a client SHOULD retry a 503); any other answer is final.
		logger.WarnContext(ctx, "upstream revoke: identity provider rejected the revocation",
			attr.SlogOAuthGrant(hint),
			attr.SlogHTTPResponseStatusCode(resp.StatusCode),
		)
		return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeRejected, retryableRejection(resp.StatusCode)
	}

	// Info rather than Debug: "Speakeasy asked a provider to destroy a token" is a
	// security-relevant event, and it is the only durable record that a
	// revocation reached the upstream. Every other outcome is either a warning
	// or a metric, so a silent success would leave the path with no evidence at
	// all when traces are unavailable.
	logger.InfoContext(ctx, "upstream revoke: token revoked",
		attr.SlogOAuthGrant(hint),
		attr.SlogOAuthIssuer(client.IssuerUrl),
	)
	return client.IssuerUrl, remotesessionmetrics.RevokeOutcomeSuccess, false
}

// tokenToRevoke picks which of the grant's two credentials to send, returning
// the plaintext token and its RFC 7009 token_type_hint, or the outcome to
// record when there is nothing it can send.
//
// The refresh token wins whenever one is present. RFC 7009 §2.1 says revoking a
// refresh token SHOULD also invalidate the access tokens derived from it, while
// revoking an access token carries no such implication — so the refresh token is
// the one credential whose revocation can plausibly kill the whole grant, and
// the access token alone would leave the refresh token live to mint replacements.
//
// Only one request is sent. Following the refresh-token revoke with a second
// call for the access token would cover upstreams that ignore the SHOULD, at the
// cost of doubling the fan-out on every bulk revoke; the spec-conforming single
// call is the deliberate choice here.
func (r *UpstreamRevoker) tokenToRevoke(ctx context.Context, tokens revocationTokens) (token string, hint string, skipped remotesessionmetrics.RevokeOutcome) {
	stored := tokens.stored
	if stored == nil {
		selected, hint := tokens.access, "access_token"
		if tokens.refresh != "" {
			selected, hint = tokens.refresh, "refresh_token"
		}
		if selected == "" {
			return "", "", remotesessionmetrics.RevokeOutcomeSkipped
		}
		return selected, hint, ""
	}

	columns, copies, hint := upstreamtokens.RemoteSessionAccessToken, stored.AccessToken, "access_token"
	if upstreamtokens.Has(stored.RefreshToken) {
		columns, copies, hint = upstreamtokens.RemoteSessionRefreshToken, stored.RefreshToken, "refresh_token"
	}
	if !upstreamtokens.Has(copies) {
		return "", "", remotesessionmetrics.RevokeOutcomeSkipped
	}

	plain, err := r.tokens.Open(ctx, nil, stored.OrganizationID, columns, copies)
	switch {
	case err != nil && orgencryption.IsUnreadable(err):
		// Logged without the session id's token material and without retry: an
		// undecryptable token cannot be sent to anyone, so there is nothing to
		// recover. The local revoke has already taken effect regardless.
		r.logger.WarnContext(ctx, "upstream revoke: stored token could not be read",
			attr.SlogOAuthGrant(hint),
			attr.SlogError(fmt.Errorf("decrypt %s: %w", hint, err)),
		)
		return "", "", remotesessionmetrics.RevokeOutcomeSkipped
	case err != nil && orgencryption.IsKeyProblem(err):
		// The organization's key could not open the token right now. The
		// caller schedules a retry where the grant has a row to record it on;
		// the local revoke has already taken effect.
		r.logger.ErrorContext(ctx, "upstream revoke: organization key could not open the stored token right now; the outbound grant stays live until a retry revokes it or it expires",
			attr.SlogOAuthGrant(hint),
			attr.SlogOrganizationID(stored.OrganizationID.String),
			attr.SlogError(fmt.Errorf("open %s: %w", hint, err)),
		)
		return "", "", remotesessionmetrics.RevokeOutcomeKeyUnavailable
	case err != nil:
		// Not a key problem, such as a database failure. The caller
		// schedules a retry like any other internal error.
		r.logger.ErrorContext(ctx, "upstream revoke: stored token could not be opened; the outbound grant stays live until a retry revokes it or it expires",
			attr.SlogOAuthGrant(hint),
			attr.SlogOrganizationID(stored.OrganizationID.String),
			attr.SlogError(fmt.Errorf("open %s: %w", hint, err)),
		)
		return "", "", remotesessionmetrics.RevokeOutcomeInternal
	}
	return plain, hint, ""
}
