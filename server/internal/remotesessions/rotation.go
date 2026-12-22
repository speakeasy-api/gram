package remotesessions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/encryption"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcp/tunnelrouting"
	"github.com/speakeasy-api/gram/server/internal/mv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauth/registration"
	"github.com/speakeasy-api/gram/server/internal/oautherr"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/clientsecrets"
	"github.com/speakeasy-api/gram/server/internal/remotesessions/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// tunnelBindingID renders an issuer's tunnel binding for ProxyRegisterRequest,
// which carries it as an optional string. Empty means direct egress.
func tunnelBindingID(binding uuid.NullUUID) string {
	if !binding.Valid {
		return ""
	}
	return binding.UUID.String()
}

// RotationTrigger names why a client registration was replaced. It is carried
// on the log line and the audit entry so an operator can tell a rotation the
// issuer forced from one an administrator asked for.
type RotationTrigger string

const (
	// RotationTriggerUpstreamRejected: the issuer's token endpoint answered
	// invalid_client for the stored client_id, and a probe confirmed it.
	RotationTriggerUpstreamRejected RotationTrigger = "upstream_rejected"

	// RotationTriggerSecretExpired: the client_secret_expires_at the issuer
	// reported at registration has passed.
	RotationTriggerSecretExpired RotationTrigger = "secret_expired"

	// RotationTriggerManual: an administrator asked for the rotation.
	RotationTriggerManual RotationTrigger = "manual"
)

var (
	// ErrClientRotationInProgress reports that another caller holds the
	// rotation lease for the client; the row will carry the replacement once
	// that caller finishes.
	ErrClientRotationInProgress = errors.New("remotesessions: client registration rotation already in progress")

	// ErrIssuerHasNoRegistrationEndpoint reports that the client's issuer
	// publishes no RFC 7591 registration endpoint, so Speakeasy has nowhere to
	// re-register the client.
	ErrIssuerHasNoRegistrationEndpoint = errors.New("remotesessions: issuer publishes no registration endpoint to re-register at")

	// ErrIssuerConfigurationChanged reports that the client moved to another
	// issuer before rotation stabilized the endpoint and transport snapshot.
	ErrIssuerConfigurationChanged = errors.New("remotesessions: issuer configuration changed during client rotation")

	// ErrClientNotRotatable reports a client whose registration is not the
	// kind a dynamic registration produces: a CIMD-mode client, whose client_id
	// is the metadata document URL, a private_key_jwt client, whose
	// registration is bound to a key set, or a self client, which uses the
	// client_credentials grant that the replacement registration does not
	// request.
	ErrClientNotRotatable = errors.New("remotesessions: client registration cannot be replaced by dynamic registration")

	// ErrClientStillRecognized reports that the issuer's token endpoint still
	// authenticates the stored client, so the rejection that prompted the
	// rotation did not mean the registration was lost.
	ErrClientStillRecognized = errors.New("remotesessions: issuer still recognizes the client")

	// ErrClientRegistrationIneligibleForIdentityProviderLogin reports that a
	// replacement registration would invalidate an existing trusted-login
	// reference. The transaction is rolled back, leaving the prior client in
	// place.
	ErrClientRegistrationIneligibleForIdentityProviderLogin = errors.New("remotesessions: replacement client is ineligible for identity-provider login")
	// ErrRotationSnapshotChanged rejects a result for a registration or issuer
	// configuration that changed across external HTTP. No replacement is saved.
	ErrRotationSnapshotChanged = errors.New("remotesessions: client or issuer changed during registration rotation")
)

// clientRotationLeaseTTL bounds the single-flight lease around one
// re-registration. It covers the token endpoint probe, the registration POST
// (each with its own shorter timeout), and the persisting transaction, so a
// slow issuer cannot let the lease lapse while a second caller registers
// another replacement.
const clientRotationLeaseTTL = 60 * time.Second

// registrationProbeTimeout bounds the token endpoint probe that confirms an
// upstream rejection before the registration is replaced.
const registrationProbeTimeout = 10 * time.Second

// registrationProbeMaxBodyBytes caps how much of the probe response is read
// to classify it.
const registrationProbeMaxBodyBytes int64 = 64 * 1024

func clientRotationLeaseKey(clientID uuid.UUID) string {
	return "remotesession:rotate_registration:" + clientID.String()
}

// RotateClientRegistrationParams describes one rotation request.
type RotateClientRegistrationParams struct {
	// ClientID is the remote_session_clients row to re-register.
	ClientID uuid.UUID

	// Trigger names why the rotation runs.
	Trigger RotationTrigger

	// ExpectedClientID is the outbound client_id the caller decided to
	// replace. Automatic triggers set it: a login that decided on a snapshot
	// and then waited for the lease may find the row already repaired by the
	// caller that held it, and must adopt that repair rather than replace the
	// replacement or send its user out with the snapshot. Empty skips the
	// check; manual rotations always run.
	ExpectedClientID string

	// Actor is who the audit feed credits; automatic rotations pass the system
	// principal.
	Actor urn.Principal

	// ActorDisplayName labels the actor in the audit feed.
	ActorDisplayName *string

	// ConfirmUpstreamRejection probes the issuer's token endpoint with the
	// stored credentials before replacing anything, and aborts with
	// ErrClientStillRecognized when the issuer still authenticates the client.
	// The automatic path sets it so a single spurious invalid_client cannot
	// force every user of the client to reconnect.
	ConfirmUpstreamRejection bool

	// OrganizationID is the organization whose audit feed records the
	// rotation: the administrator's active organization, or the organization
	// the login belongs to. It covers legacy rows whose own organization_id was
	// never backfilled; an empty value falls back to the row's.
	OrganizationID string

	// RegistrationScope is what the replacement registers when the client
	// stores no scope: the scope the triggering login requests. Empty falls
	// back to what a login without a resource would request.
	RegistrationScope []string
}

// ClientRotator re-registers a remote_session_client with its issuer in
// place. The row keeps its id, so the inbound session issuer bindings, MCP server
// attachments, and key set links that reference it survive; only the outbound
// client_id, secret, and their issuer-reported stamps change. Every outbound
// session minted against the old client_id is revoked, because the issuer
// binds grants to the client that obtained them and the replacement cannot
// redeem them.
type ClientRotator struct {
	logger *slog.Logger
	db     *pgxpool.Pool
	enc    *encryption.Client
	policy *guardian.Policy

	// secrets reads the client's stored secret and stores its replacement.
	secrets *clientsecrets.Secrets

	// tunnels carries the probe and the re-registration for an issuer bound to
	// a tunneled MCP server. Both endpoints they reach — the token endpoint and
	// the registration endpoint — are private addresses for such an issuer, so
	// without this a rotation can never complete and the stale registration
	// stands: every login then fails at the issuer until an administrator
	// re-registers the client by hand.
	tunnels *tunnelrouting.HTTPClient

	// origins decides the redirect_uri a re-registration submits. A rotation
	// keeps the client's recorded origin, so it never moves an existing row.
	origins     CallbackOrigins
	locks       cache.Cache
	revoker     *UpstreamRevoker
	auditLogger *audit.Logger

	// registrationTelemetry records the classification of a failed
	// re-registration. A rotation is a dynamic client registration like any
	// other, and its failures are the ones that strand logins at the issuer.
	registrationTelemetry registration.Recorder
}

// NewClientRotator wires a rotator over the same database, encryption key,
// egress policy, and lease cache the refresh path uses.
func NewClientRotator(logger *slog.Logger, db *pgxpool.Pool, enc *encryption.Client, secrets *clientsecrets.Secrets, policy *guardian.Policy, tunnels *tunnelrouting.HTTPClient, locks cache.Cache, serverURL *url.URL, revoker *UpstreamRevoker, auditLogger *audit.Logger, registrationTelemetry registration.Recorder) *ClientRotator {
	return &ClientRotator{
		logger:      logger,
		db:          db,
		enc:         enc,
		secrets:     secrets,
		policy:      policy,
		tunnels:     tunnels,
		origins:     DefaultCallbackOrigins(serverURL),
		locks:       locks,
		revoker:     revoker,
		auditLogger: auditLogger,

		registrationTelemetry: registrationTelemetry,
	}
}

// Rotate replaces the client's outbound registration and returns the updated
// row. The replacement is registered at the registration endpoint the client's
// issuer publishes, as discovery last refreshed it, so the endpoint stays
// current across issuer metadata changes. Automatic callers adopt a replacement
// found before submission. Changes during HTTP instead fail closed: the result
// is not published and any registration obtained is abandoned at the issuer.
//
// The lease, probe and registration POST all happen outside a transaction.
// Revalidate before each HTTP call; lock issuer then client and revalidate both
// versions before publishing. A network side effect cannot be rolled back, but
// it must never overwrite a concurrently reconfigured local binding.
func (r *ClientRotator) Rotate(ctx context.Context, params RotateClientRegistrationParams) (repo.RemoteSessionClient, error) {
	var zero repo.RemoteSessionClient

	leaseKey := clientRotationLeaseKey(params.ClientID)
	leaseOwner := uuid.NewString()
	leaseLocks, ok := r.locks.(cache.RenewableLeaseCache)
	if !ok {
		return zero, errors.New("client rotation requires an ownership-aware renewable lease cache")
	}
	held, err := leaseLocks.AcquireLease(ctx, leaseKey, leaseOwner, clientRotationLeaseTTL)
	if err != nil {
		return zero, fmt.Errorf("acquire client rotation lease: %w", err)
	}
	if !held {
		return zero, ErrClientRotationInProgress
	}
	defer o11y.LogDefer(ctx, r.logger, "failed to release client rotation lease", func() error {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
		defer cancel()
		_, releaseErr := leaseLocks.ReleaseLeaseIfOwner(releaseCtx, leaseKey, leaseOwner)
		if releaseErr != nil {
			return fmt.Errorf("release client rotation lease: %w", releaseErr)
		}
		return nil
	})

	// ClientID is selected by the tenant-authorized admin or login path. The
	// query additionally checks issuer visibility from that client's tenant;
	// returning issuer ownership alone would not validate a stale binding.
	initial, err := repo.New(r.db).GetRemoteSessionClientForRotation(ctx, params.ClientID)
	if err != nil {
		return zero, fmt.Errorf("load outbound session client for rotation: %w", err)
	}
	// A self client's credentials are provisioned by an administrator, and
	// its upstream rejection marker records a refused client credentials
	// grant, not a lost dynamic registration. Only an administrator replaces
	// them.
	if CredentialOwner(initial.RemoteSessionClient.CredentialOwner) == CredentialOwnerSelf && params.Trigger != RotationTriggerManual {
		return zero, fmt.Errorf("%w: automatic registration rotation", ErrSelfCredentialClient)
	}

	releaseAdmission, err := admitRegistration(ctx, r.db)
	if err != nil {
		return zero, fmt.Errorf("admit issuer rotation: %w", err)
	}
	defer releaseAdmission()

	conn, err := r.db.Acquire(ctx)
	if err != nil {
		return zero, fmt.Errorf("acquire issuer rotation lock connection: %w", err)
	}
	q := repo.New(conn)
	lockedIssuerID := initial.RemoteSessionClient.RemoteSessionIssuerID
	releaseRegistration, err := lockRegistrationIssuer(ctx, conn, lockedIssuerID)
	if err != nil {
		conn.Release()
		return zero, fmt.Errorf("lock issuer registration for rotation: %w", err)
	}
	releaseRegistration = sync.OnceFunc(releaseRegistration)
	defer releaseRegistration()
	if err := q.LockRemoteSessionIssuerForClientBindingSession(ctx, lockedIssuerID); err != nil {
		// Cancellation can race PostgreSQL granting a session lock. Remove the
		// connection from the pool and close it so an ambiguous acquisition can
		// never return a lock-owning session for unrelated work.
		releaseRegistration()
		rawConn := conn.Hijack()
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
		closeErr := rawConn.Close(closeCtx)
		cancel()
		if closeErr != nil {
			return zero, fmt.Errorf("lock issuer configuration for client rotation: %w", errors.Join(err, fmt.Errorf("discard ambiguous lock connection: %w", closeErr)))
		}
		return zero, fmt.Errorf("lock issuer configuration for client rotation: %w", err)
	}
	issuerLockReleased := false
	releaseIssuerLock := func() error {
		if issuerLockReleased {
			return nil
		}
		issuerLockReleased = true
		releaseRegistration()

		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
		_, unlockErr := q.UnlockRemoteSessionIssuerForClientBindingSession(releaseCtx, lockedIssuerID)
		cancel()
		if unlockErr == nil {
			conn.Release()
			return nil
		}

		// A failed unlock leaves the session's lock state ambiguous. Discard the
		// connection instead of returning a potentially lock-owning session to
		// the pool for unrelated work.
		rawConn := conn.Hijack()
		closeCtx, closeCancel := context.WithTimeout(context.WithoutCancel(ctx), refreshReleaseTimeout)
		closeErr := rawConn.Close(closeCtx)
		closeCancel()
		if closeErr != nil {
			return errors.Join(
				fmt.Errorf("unlock issuer configuration: %w", unlockErr),
				fmt.Errorf("discard issuer lock connection: %w", closeErr),
			)
		}
		return fmt.Errorf("unlock issuer configuration: %w", unlockErr)
	}
	defer o11y.LogDefer(ctx, r.logger, "failed to unlock issuer configuration after client rotation", releaseIssuerLock)
	renewed, err := leaseLocks.RenewLease(ctx, leaseKey, leaseOwner, clientRotationLeaseTTL)
	if err != nil {
		return zero, fmt.Errorf("renew client rotation lease after issuer lock wait: %w", err)
	}
	if !renewed {
		return zero, ErrClientRotationInProgress
	}

	row, err := q.GetRemoteSessionClientForRotation(ctx, params.ClientID)
	if err != nil {
		return zero, fmt.Errorf("reload outbound session client under issuer rotation lock: %w", err)
	}
	if row.RemoteSessionClient.RemoteSessionIssuerID != lockedIssuerID {
		return zero, ErrRotationSnapshotChanged
	}
	current := row.RemoteSessionClient

	logger := r.logger.With(
		attr.SlogRemoteSessionClientID(current.ID.String()),
		attr.SlogOAuthIssuer(row.IssuerUrl),
		attr.SlogReason(string(params.Trigger)),
	)

	// The caller decided to rotate on a snapshot taken before it held the
	// lease. If the row moved in between, another rotation already replaced
	// the registration, or a probe already found the issuer still recognizes
	// it; either way the current row is the one to use and the issuer is not
	// contacted again. Rotating the replacement would revoke every session
	// its users just re-established, and probing the replacement only to hand
	// back the caller's snapshot would send its user out with the dead
	// client_id. This runs before every refusal below: a row another caller
	// already repaired is the one to use even when Speakeasy could not rotate it
	// again, such as an issuer whose metadata has since lost its registration
	// endpoint.
	if params.Trigger != RotationTriggerManual {
		if params.ExpectedClientID != "" && current.ClientID != params.ExpectedClientID {
			logger.InfoContext(ctx, "client registration was already replaced by a concurrent rotation; adopting the replacement")
			return current, nil
		}
		if !rotationTriggerApplies(current, params.Trigger, time.Now()) {
			logger.InfoContext(ctx, "client registration no longer needs rotation; adopting the current row")
			return current, nil
		}
	}

	// EMA grants describe this exact registration. Ordinary interactive rotation
	// must not silently replace it with an authorization-code-only registration.
	ownerOrganizationID := current.OrganizationID.String
	if current.ProjectID.Valid {
		ownerOrganizationID = conv.Default(ownerOrganizationID, params.OrganizationID)
	}
	rotationOrganizationID, err := lifecycleOrganization(ctx, q, ownerOrganizationID, current.ProjectID.UUID)
	if err != nil {
		return zero, err
	}
	emaCount, err := q.CountActiveEMABindingsForClient(ctx, repo.CountActiveEMABindingsForClientParams{ClientID: conv.ToNullUUID(current.ID), OrganizationID: rotationOrganizationID, ProjectID: current.ProjectID.UUID})
	if err := requireNoEMABindings(emaCount, err); err != nil {
		return zero, err
	}

	// Only a registration a dynamic registration could reproduce is replaced.
	if !canReregister(current.ClientIDMetadataUri, current.IdentityProviderConnectionID, current.TokenEndpointAuthMethod, current.CredentialOwner) {
		return zero, ErrClientNotRotatable
	}
	endpoint := strings.TrimSpace(row.IssuerRegistrationEndpoint.String)
	if endpoint == "" {
		return zero, ErrIssuerHasNoRegistrationEndpoint
	}

	headers, err := directIssuerHeaders(ctx, conn, r.secrets, current.RemoteSessionIssuerID, row.IssuerTunneledMcpServerID)
	if err != nil {
		return zero, fmt.Errorf("load registration headers: %w", err)
	}
	if params.ConfirmUpstreamRejection {
		if err := revalidateRotationSnapshot(ctx, q, row); err != nil {
			return zero, err
		}
		recognized, err := r.upstreamRecognizesClient(ctx, conn, row, headers)
		if err != nil {
			return zero, fmt.Errorf("probe issuer for client registration: %w", err)
		}
		if recognized {
			// A probe can only clear rejection for the exact binding it authenticated.
			probeTx, err := conn.Begin(ctx)
			if err != nil {
				return zero, fmt.Errorf("begin rotation probe publication: %w", err)
			}
			defer o11y.NoLogDefer(func() error { return probeTx.Rollback(ctx) })
			probeRepo := repo.New(probeTx)
			if err := lockRotationSnapshot(ctx, probeRepo, row, rotationOrganizationID); err != nil {
				return zero, err
			}
			if _, err := probeRepo.ClearRemoteSessionClientUpstreamRejected(ctx, repo.ClearRemoteSessionClientUpstreamRejectedParams{ID: current.ID, ClientID: current.ClientID}); err != nil {
				return zero, fmt.Errorf("clear upstream rejection after rotation probe: %w", err)
			}
			if err := probeTx.Commit(ctx); err != nil {
				return zero, fmt.Errorf("commit rotation probe result: %w", err)
			}

			logger.WarnContext(ctx, "issuer still recognizes the client registration; rotation skipped and rejection marker cleared")
			return zero, ErrClientStillRecognized
		}
	}

	// Re-read again after a negative probe, immediately before registration.
	if err := revalidateRotationSnapshot(ctx, q, row); err != nil {
		return zero, err
	}
	// A registration cannot be undone, so confirm the replacement's secret can
	// be stored before asking the issuer for one.
	if err := r.secrets.RequireUsable(ctx, conn, clientOwner(current)); err != nil {
		return zero, fmt.Errorf("check client secret key before re-registration: %w", err)
	}
	// The replacement is registered over whatever transport the issuer names,
	// so a bound issuer's private registration endpoint is reachable. This is
	// the rotator's own system path: it re-registers a client an administrator
	// already authorized, at the endpoint the issuer row already carries, so
	// it does not widen who can create a tunnel binding.
	registered, err := registerDynamicClient(ctx, r.policy, r.tunnels, r.origins.ForClient(current.CallbackBaseUrl), ProxyRegisterRequest{
		RemoteSessionIssuerID:   nil,
		RegistrationEndpoint:    endpoint,
		Scope:                   conv.PtrEmpty(strings.Join(rotationRegistrationScope(row, params.RegistrationScope), " ")),
		TokenEndpointAuthMethod: conv.PtrEmpty(current.TokenEndpointAuthMethod.String),
		TunneledMcpServerID:     conv.PtrEmpty(tunnelBindingID(row.IssuerTunneledMcpServerID)),
	}, r.registrationTelemetry, headers)
	if err != nil {
		return zero, fmt.Errorf("re-register client with issuer: %w", err)
	}
	renewed, err = leaseLocks.RenewLease(ctx, leaseKey, leaseOwner, clientRotationLeaseTTL)
	if err != nil {
		return zero, fmt.Errorf("renew client rotation lease after registration: %w", err)
	}
	if !renewed {
		return zero, ErrClientRotationInProgress
	}

	issuedAt := registered.ClientIDIssuedAt
	if !issuedAt.Valid {
		issuedAt = conv.ToPGTimestamptz(time.Now().UTC())
	}
	// An expiry that is not after the issuance would mark the replacement
	// expired the moment it lands, and every later login would rotate again
	// and revoke every session each time. Record no expiry instead; a
	// registration the issuer really drops still surfaces as invalid_client.
	secretExpiresAt := registered.ClientSecretExpiresAt
	if secretExpiresAt.Valid && !secretExpiresAt.Time.After(issuedAt.Time) {
		logger.WarnContext(ctx, "issuer reported a client secret expiry at or before its issuance; recording no expiry")
		secretExpiresAt = pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}
	}

	dbtx, err := conn.Begin(ctx)
	if err != nil {
		return zero, fmt.Errorf("begin client rotation transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	txRepo := repo.New(dbtx)
	// Serialize publication with issuer mutation, then client mutation. No
	// transaction or row lock is retained during probe/registration HTTP.
	if err := lockRotationSnapshot(ctx, txRepo, row, rotationOrganizationID); err != nil {
		return zero, err
	}
	// Re-check lifecycle scope after HTTP. The registration session lock has
	// prevented EMA preparation from installing a binding during submission.
	if err := guardEMABindingsForClient(ctx, txRepo, rotationOrganizationID, current.ProjectID.UUID, current.ID); err != nil {
		return zero, err
	}

	// Trusted-login links take this issuer advisory lock before sharing the
	// client row. Rotation follows the same order before its compare-and-swap,
	// so a link either validates the replacement or is visible to the
	// resulting-state validation below.
	if err := txRepo.LockRemoteSessionIssuerForClientBinding(ctx, current.RemoteSessionIssuerID); err != nil {
		return zero, fmt.Errorf("lock outbound session issuer for client rotation: %w", err)
	}

	auditOrganizationID := conv.Default(params.OrganizationID, current.OrganizationID.String)
	var issuerIDs []uuid.UUID
	if auditOrganizationID != "" {
		issuerIDs, err = txRepo.ListVisibleRemoteSessionClientPlacementIssuers(ctx, repo.ListVisibleRemoteSessionClientPlacementIssuersParams{
			OrganizationID: auditOrganizationID, ProjectID: current.ProjectID.UUID, RemoteSessionClientID: current.ID,
		})
		if err != nil {
			return zero, fmt.Errorf("list client placements for rotation audit: %w", err)
		}
	}
	beforeView, err := mv.BuildRemoteSessionClientView(current, issuerIDs)
	if err != nil {
		return zero, fmt.Errorf("build client view before rotation: %w", err)
	}

	updated, err := txRepo.ReplaceRemoteSessionClientRegistration(ctx, repo.ReplaceRemoteSessionClientRegistrationParams{
		ClientID:                registered.ClientID,
		ClientIDIssuedAt:        issuedAt,
		ClientSecretExpiresAt:   secretExpiresAt,
		TokenEndpointAuthMethod: conv.ToPGTextEmpty(conv.Default(registered.TokenEndpointAuthMethod, current.TokenEndpointAuthMethod.String)),
		ID:                      current.ID,
		ExpectedClientID:        current.ClientID,
		ExpectedUpdatedAt:       current.UpdatedAt,
		ExpectedIssuerID:        current.RemoteSessionIssuerID,
		ExpectedProjectID:       current.ProjectID,
		ExpectedOrganizationID:  current.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, ErrRotationSnapshotChanged
	}
	if err != nil {
		return zero, fmt.Errorf("persist re-registered client: %w", err)
	}
	// The replacement's secret, or none for a public registration. A write
	// fenced by a transition seals the same secret again; the issuer is never
	// asked to register again.
	if registered.ClientSecret != "" {
		updated, err = r.secrets.Set(ctx, dbtx, updated.ID, clientOwner(updated), []byte(registered.ClientSecret), secretExpiresAt)
	} else {
		updated, err = r.secrets.Clear(ctx, dbtx, updated.ID, clientOwner(updated))
	}
	if err != nil {
		if errors.Is(err, clientsecrets.ErrClientNotFound) {
			return zero, ErrRotationSnapshotChanged
		}
		logger.ErrorContext(ctx, "store re-registered client secret; the new outbound registration is abandoned", attr.SlogOAuthClientID(registered.ClientID), attr.SlogError(err))
		return zero, fmt.Errorf("store re-registered client secret: %w", err)
	}

	trustedReferenceCount, err := txRepo.CountTrustedUserSessionIssuersByRemoteSessionClientID(ctx, updated.ID)
	if err != nil {
		return zero, fmt.Errorf("count identity-provider login references after client rotation: %w", err)
	}
	if trustedReferenceCount > 0 {
		pair, pairErr := txRepo.LockTrustedRemoteSessionClientForOrganization(ctx, repo.LockTrustedRemoteSessionClientForOrganizationParams{
			ClientID:       updated.ID,
			IssuerID:       updated.RemoteSessionIssuerID,
			OrganizationID: updated.OrganizationID.String,
		})
		if errors.Is(pairErr, pgx.ErrNoRows) {
			return zero, fmt.Errorf("%w: linked client no longer forms an eligible organization issuer/client pair", ErrClientRegistrationIneligibleForIdentityProviderLogin)
		}
		if pairErr != nil {
			return zero, fmt.Errorf("load identity-provider login pair after client rotation: %w", pairErr)
		}
		if validationErr := ValidateTrustedIdentityProviderClient(pair.RemoteSessionClient, pair.RemoteSessionIssuer); validationErr != nil {
			return zero, fmt.Errorf("%w: %w", ErrClientRegistrationIneligibleForIdentityProviderLogin, validationErr)
		}
	}

	cascaded, err := txRepo.SoftDeleteRemoteSessionsByClientID(ctx, repo.SoftDeleteRemoteSessionsByClientIDParams{EndedReason: EndedReasonRegistrationChanged.stored(), RemoteSessionClientID: updated.ID})
	if err != nil {
		return zero, fmt.Errorf("revoke outbound sessions of the replaced client: %w", err)
	}

	afterView, err := mv.BuildRemoteSessionClientView(updated, issuerIDs)
	if err != nil {
		return zero, fmt.Errorf("build client view after rotation: %w", err)
	}
	// Global clients have no organization to credit the entry to; every other
	// tier records the rotation the same way an administrator's update is.
	if auditOrganizationID != "" {
		if err := r.auditLogger.LogRemoteSessionClientUpdate(ctx, dbtx, audit.LogRemoteSessionClientUpdateEvent{
			OrganizationID:         auditOrganizationID,
			ProjectID:              orgProjectID(updated.ProjectID),
			Actor:                  params.Actor,
			ActorDisplayName:       params.ActorDisplayName,
			ActorSlug:              nil,
			RemoteSessionClientURN: urn.NewRemoteSessionClient(updated.ID),
			ClientID:               updated.ClientID,
			SnapshotBefore:         beforeView,
			SnapshotAfter:          afterView,
		}); err != nil {
			return zero, fmt.Errorf("log client registration rotation: %w", err)
		}
	}

	if err := dbtx.Commit(ctx); err != nil {
		return zero, fmt.Errorf("commit client rotation: %w", err)
	}

	// Detached revocation workers read client metadata from the pool. Release
	// the dedicated advisory-lock connection first so a constrained pool cannot
	// deadlock waiting for the connection this rotation still owns.
	_ = o11y.LogDefer(ctx, r.logger, "failed to unlock issuer configuration after client rotation", releaseIssuerLock)

	// The revoked sessions' tokens are dropped at the issuer on the same
	// best-effort terms as a delete: post-commit, bounded, never surfaced.
	// They were issued to the replaced registration, so that is who revokes
	// them, and a failure is not retried as its replacement.
	r.revoker.RevokeAllIssuedToDetached(ctx, revokedCredentials(cascaded), issuingClientAuth(current))

	logger.InfoContext(ctx, "replaced the client registration with the issuer; outbound sessions minted against the old client were revoked",
		attr.SlogDBUpdatedRowsCount(int64(len(cascaded))),
	)
	return updated, nil
}

// rotationTriggerApplies reports whether the condition that prompted a
// rotation still holds on the row as it is now. A rejection is outstanding
// while its marker is set; an expiry is outstanding while the recorded
// client_secret_expires_at is in the past. A replaced registration clears the
// marker and carries the issuer's new expiry, so either trigger stops applying
// once another caller has repaired the row.
func rotationTriggerApplies(row repo.RemoteSessionClient, trigger RotationTrigger, now time.Time) bool {
	switch trigger {
	case RotationTriggerUpstreamRejected:
		return row.UpstreamRejectedAt.Valid
	case RotationTriggerSecretExpired:
		return row.ClientSecretExpiresAt.Valid && !row.ClientSecretExpiresAt.Time.After(now)
	case RotationTriggerManual:
		return true
	default:
		return true
	}
}

// awaitRotation polls the client row while another caller holds the rotation
// lease, returning the row once its client_id no longer matches staleClientID
// or once the trigger the caller acted on no longer applies to it: the
// winner's probe cleared a rejection marker, or the winner's replacement
// carries an expiry that has not passed. An expiry-triggered wait starts with
// no rejection marker, so it must not treat the marker's absence as
// completion. It gives up after the refresh wait budget, the same bound the
// refresh path puts on waiting for a concurrent winner, and reports
// ErrClientRotationInProgress so the caller proceeds with what it has.
func (r *ClientRotator) awaitRotation(ctx context.Context, clientID uuid.UUID, staleClientID string, trigger RotationTrigger) (repo.RemoteSessionClient, error) {
	var zero repo.RemoteSessionClient
	q := repo.New(r.db)
	deadline := time.Now().Add(refreshWaitBudget)
	for {
		row, err := q.GetRemoteSessionClientForRotation(ctx, clientID)
		if err != nil {
			return zero, fmt.Errorf("poll outbound session client during rotation: %w", err)
		}
		current := row.RemoteSessionClient
		if current.ClientID != staleClientID || !rotationTriggerApplies(current, trigger, time.Now()) {
			return current, nil
		}
		if time.Now().After(deadline) {
			return zero, ErrClientRotationInProgress
		}
		select {
		case <-ctx.Done():
			return zero, fmt.Errorf("wait for concurrent client rotation: %w", ctx.Err())
		case <-time.After(refreshWaitPoll):
		}
	}
}

// upstreamRecognizesClient asks the issuer's token endpoint whether it still
// authenticates the stored client. A refresh_token grant with a made-up token
// is enough: an issuer authenticates the client before it looks at the grant,
// so invalid_client means the registration is gone, and an error the issuer
// can only produce after authenticating the client (invalid_grant above all)
// means the client is still on file. Anything else is an error rather than
// either verdict: a 5xx, a 429, a transport failure, an answer that cannot be
// classified, or an OAuth error such as temporarily_unavailable or
// server_error that says nothing about the client. Treating those as
// recognition would clear a genuine rejection marker while the grant is
// already gone, leaving the client reconnecting with the dead client_id until
// its next rejection; so an issuer having a bad minute neither rotates nor
// exonerates the client.
func (r *ClientRotator) upstreamRecognizesClient(ctx context.Context, db repo.DBTX, row repo.GetRemoteSessionClientForRotationRow, headers issuerHeaders) (bool, error) {
	client := row.RemoteSessionClient
	tokenEndpoint := row.IssuerTokenEndpoint.String
	if tokenEndpoint == "" {
		return false, fmt.Errorf("issuer %q has no token endpoint to probe", row.IssuerUrl)
	}

	clientSecret := ""
	if stored := clientsecrets.Stored(client.ClientSecretEncrypted, client.ClientSecretOrgEncrypted); clientsecrets.Has(stored) {
		secret, err := r.secrets.Open(ctx, db, clientOwner(client), stored)
		if err != nil {
			return false, fmt.Errorf("open stored client secret: %w", err)
		}
		clientSecret = secret
	}
	method, err := ResolveTokenEndpointAuthMethod(client.TokenEndpointAuthMethod.String, clientSecret)
	if err != nil {
		return false, fmt.Errorf("resolve token endpoint auth method: %w", err)
	}

	probeToken, err := randomToken(16)
	if err != nil {
		return false, fmt.Errorf("generate probe refresh token: %w", err)
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", probeToken)

	probeCtx, cancel := context.WithTimeout(ctx, registrationProbeTimeout)
	defer cancel()
	req, err := NewTokenEndpointRequest(probeCtx, tokenEndpoint, form, TokenEndpointClientAuth{
		Method:                method,
		RemoteSessionClientID: client.ID,
		OrganizationID:        client.OrganizationID.String,
		JSONWebKeySetID:       client.JsonWebKeySetID.UUID,
		ClientID:              client.ClientID,
		ClientSecret:          clientSecret,
		AssertionAudience:     "",
		AssertionSigner:       nil,
	})
	if err != nil {
		return false, fmt.Errorf("build probe request: %w", err)
	}
	doer, err := upstreamHTTPDoer(noRedirectClient(r.policy.Client()), r.tunnels, row.IssuerTunneledMcpServerID, headers)
	if err != nil {
		return false, fmt.Errorf("select probe transport: %w", err)
	}
	resp, err := doer.Do(req)
	if err != nil {
		return false, fmt.Errorf("post probe to token endpoint: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	body, err := io.ReadAll(io.LimitReader(resp.Body, registrationProbeMaxBodyBytes))
	if err != nil {
		return false, fmt.Errorf("read probe response: %w", err)
	}
	if resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests {
		return false, fmt.Errorf("token endpoint answered the probe with HTTP %d", resp.StatusCode)
	}
	// Only a 2xx or an OAuth error says anything about the client: a terminal
	// 1xx is not an answer, and redirects are not followed.
	if resp.StatusCode < http.StatusOK || (resp.StatusCode >= http.StatusMultipleChoices && resp.StatusCode < http.StatusBadRequest) {
		return false, fmt.Errorf("token endpoint answered the probe with HTTP %d", resp.StatusCode)
	}
	parsed, ok := oautherr.ParseTokenError(body)
	if !ok {
		if resp.StatusCode < http.StatusBadRequest {
			// A token for a made-up grant is not something to explain away;
			// whatever the issuer did, it authenticated the client to do it.
			return true, nil
		}
		return false, fmt.Errorf("token endpoint answered the probe with HTTP %d and no recognizable OAuth error", resp.StatusCode)
	}
	switch code := oautherr.CanonicalTokenErrorCode(parsed.Code); code {
	case oautherr.CodeInvalidClient:
		return false, nil
	case oautherr.CodeInvalidGrant, oautherr.CodeUnauthorizedClient, oautherr.CodeInvalidScope, oautherr.CodeUnsupportedGrantType:
		// Each of these is a verdict on the grant or the client's permissions,
		// which the issuer only reaches after authenticating the client.
		return true, nil
	default:
		return false, fmt.Errorf("token endpoint answered the probe with %q, which does not say whether the client is registered", code)
	}
}

// rotateRejectedRegistration replaces the client's outbound registration when
// the issuer has stopped recognizing it, returning the client to send to the
// authorize endpoint. Any failure leaves the client as it was: the login then
// fails at the issuer exactly as it would have without this step, and the
// warning here names why. scopes is what the login requests, registered when
// the client stores none.
func (m *ChallengeManager) rotateRejectedRegistration(ctx context.Context, organizationID string, client Client, scopes []string) Client {
	trigger, needed := client.needsRegistrationRotation(time.Now())
	if !needed {
		return client
	}

	actorLabel := "System"
	rotated, err := m.rotator.Rotate(ctx, RotateClientRegistrationParams{
		ClientID:                 client.ID,
		Trigger:                  trigger,
		ExpectedClientID:         client.ExternalClientID,
		Actor:                    urn.NewPrincipal(urn.PrincipalTypeUser, "system"),
		ActorDisplayName:         &actorLabel,
		ConfirmUpstreamRejection: trigger == RotationTriggerUpstreamRejected,
		OrganizationID:           organizationID,
		RegistrationScope:        scopes,
	})
	if errors.Is(err, ErrClientStillRecognized) {
		// The rejection was spurious and its marker is already cleared; the
		// stored client is the right one to send.
		return client
	}
	if errors.Is(err, ErrClientRotationInProgress) {
		// Another login is replacing the registration right now. Sending this
		// user to the authorize endpoint with the client it is replacing would
		// land them on the issuer's error page, so wait for the winner's row
		// instead; it finishes within a few seconds.
		rotated, err = m.rotator.awaitRotation(ctx, client.ID, client.ExternalClientID, trigger)
	}
	if err != nil {
		m.logger.WarnContext(ctx, "could not replace a client registration the issuer no longer recognizes; proceeding with the stored client",
			attr.SlogRemoteSessionClientID(client.ID.String()),
			attr.SlogOAuthIssuer(client.IssuerURL),
			attr.SlogReason(string(trigger)),
			attr.SlogError(err),
		)
		return client
	}

	client.ExternalClientID = rotated.ClientID
	client.LegacyCallbackUrl = rotated.LegacyCallbackUrl
	client.ClientSecretExpiresAt = timestampPtr(rotated.ClientSecretExpiresAt)
	client.UpstreamRejectedAt = timestampPtr(rotated.UpstreamRejectedAt)
	return client
}

// rotationRegistrationScope keeps a replacement registered for what logins
// request: a registration naming no scope can leave a provider granting less.
// The client serves every resource on its issuer, so the triggering login's
// request widens the issuer-level scope rather than replacing it.
func rotationRegistrationScope(row repo.GetRemoteSessionClientForRotationRow, requested []string) []string {
	if len(row.RemoteSessionClient.Scope) > 0 {
		return row.RemoteSessionClient.Scope
	}
	scope := issuerRegistrationScope(row.IssuerScopesSupported, row.IssuerScopeOverride, row.IssuerOmitScopeFallback, issuerLevelResource())
	for _, s := range requested {
		if !slices.Contains(scope, s) {
			scope = append(scope, s)
		}
	}
	return scope
}

// timestampPtr is the nullable form of a pgtype.Timestamptz.
func timestampPtr(ts pgtype.Timestamptz) *time.Time {
	if !ts.Valid {
		return nil
	}
	t := ts.Time
	return &t
}

// The client CAS alone cannot see changes to issuer configuration. Compare the
// issuer's registration inputs, not its timestamp: discovery also advances that
// timestamp when refreshing unrelated metadata or restating unchanged endpoints.
func revalidateRotationSnapshot(ctx context.Context, q *repo.Queries, expected repo.GetRemoteSessionClientForRotationRow) error {
	current, err := q.GetRemoteSessionClientForRotation(ctx, expected.RemoteSessionClient.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRotationSnapshotChanged
	}
	if err != nil {
		return fmt.Errorf("revalidate rotation binding snapshot: %w", err)
	}
	if current.RemoteSessionClient.RemoteSessionIssuerID != expected.RemoteSessionClient.RemoteSessionIssuerID ||
		current.RemoteSessionClient.ProjectID != expected.RemoteSessionClient.ProjectID ||
		current.RemoteSessionClient.OrganizationID != expected.RemoteSessionClient.OrganizationID ||
		current.RemoteSessionClient.ClientID != expected.RemoteSessionClient.ClientID ||
		!sameTimestamp(current.RemoteSessionClient.UpdatedAt, expected.RemoteSessionClient.UpdatedAt) ||
		current.IssuerProjectID != expected.IssuerProjectID ||
		current.IssuerOrganizationID != expected.IssuerOrganizationID ||
		current.IssuerUrl != expected.IssuerUrl ||
		current.IssuerTokenEndpoint != expected.IssuerTokenEndpoint ||
		current.IssuerRegistrationEndpoint != expected.IssuerRegistrationEndpoint ||
		current.IssuerTunneledMcpServerID != expected.IssuerTunneledMcpServerID {
		return ErrRotationSnapshotChanged
	}
	return nil
}

func lockRotationSnapshot(ctx context.Context, q *repo.Queries, expected repo.GetRemoteSessionClientForRotationRow, organizationID string) error {
	if _, err := q.LockRotationIssuerSnapshot(ctx, repo.LockRotationIssuerSnapshotParams{ID: expected.RemoteSessionClient.RemoteSessionIssuerID, ProjectID: expected.IssuerProjectID, OrganizationID: expected.IssuerOrganizationID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRotationSnapshotChanged
		}
		return fmt.Errorf("lock rotation issuer snapshot: %w", err)
	}
	if _, err := q.LockEMAClientForLifecycle(ctx, repo.LockEMAClientForLifecycleParams{ID: expected.RemoteSessionClient.ID, ProjectID: expected.RemoteSessionClient.ProjectID.UUID, OrganizationID: organizationID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrRotationSnapshotChanged
		}
		return fmt.Errorf("lock rotation client snapshot: %w", err)
	}
	return revalidateRotationSnapshot(ctx, q, expected)
}
