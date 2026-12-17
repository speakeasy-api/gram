package activities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/workos/workos-go/v6/pkg/events"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	adminrepo "github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth/chatsessions"
	"github.com/speakeasy-api/gram/server/internal/auth/orgslug"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/database"
	directoryrepo "github.com/speakeasy-api/gram/server/internal/directory/repo"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgid "github.com/speakeasy-api/gram/server/internal/organizations/id"
	"github.com/speakeasy-api/gram/server/internal/organizations/orgprovision"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/orgexecution"
	"github.com/speakeasy-api/gram/server/internal/orglifecycle"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	pluginassignments "github.com/speakeasy-api/gram/server/internal/plugins/assignments"
	"github.com/speakeasy-api/gram/server/internal/productfeatures"
	"github.com/speakeasy-api/gram/server/internal/signins"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
	workosrepo "github.com/speakeasy-api/gram/server/internal/thirdparty/workos/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
)

const workosOrgEventsPageSize = 100

type ProcessWorkOSOrganizationEventsParams struct {
	WorkOSOrganizationID string `json:"workos_organization_id,omitempty"`
	// SinceEventID lets a caller override the DB cursor for this run. Workflow
	// triggers always pass nil and let the activity load the cursor from
	// `workos_organization_syncs`. The override exists for manual reconcile /
	// backfill paths (future PRs) that want to replay from a specific event.
	SinceEventID *string `json:"since_event_id,omitempty"`
}

type ProcessWorkOSOrganizationEventsResult struct {
	SinceEventID string `json:"since_event_id"`
	LastEventID  string `json:"last_event_id"`
	HasMore      bool   `json:"has_more"`
}

// IdentityMapRefreshSignaler requests an immediate ClickHouse identity map
// sync after directory changes, instead of waiting out the sync schedule.
// Optional: nil means changes converge at the next scheduled tick.
type IdentityMapRefreshSignaler interface {
	SignalIdentityMapRefresh(ctx context.Context) error
}

// ProcessWorkOSOrganizationEvents pages through WorkOS organization-scoped events
// since the stored cursor, applying supported organization, role, membership,
// and Directory Sync events in a transaction before advancing the cursor.
type ProcessWorkOSOrganizationEvents struct {
	db           *pgxpool.Pool
	logger       *slog.Logger
	workosClient WorkOSClient
	identityMap  IdentityMapRefreshSignaler
	// userInfoCache mirrors the identity resolver's cached user info (same
	// key shape and suffix as the resolver wiring in cmd/gram) so that
	// deprovisioning events can invalidate a user's cached org memberships
	// instead of waiting out the cache TTL.
	userInfoCache cache.TypedCacheObject[sessions.CachedUserInfo]
	// revokedTokens is the access-token revocation cache.
	revokedTokens signins.TokenRevoker
	deliverer     *signins.Deliverer
	flags         feature.Provider

	// newOrganizationDefaultHost is recorded as the default host of
	// organizations created from WorkOS events.
	newOrganizationDefaultHost pgtype.Text

	// issuerHosts are the hosts the shared authorization server of an
	// organization's first MCP sign-in is served on.
	issuerHosts authserver.Hosts

	orgCreations *orgprovision.CreationRecorder
}

// NewProcessWorkOSOrganizationEvents builds the activity. issuerHosts are the
// hosts the shared authorization server of a created organization's first MCP
// sign-in is served on.
func NewProcessWorkOSOrganizationEvents(logger *slog.Logger, db *pgxpool.Pool, workosClient WorkOSClient, cacheAdapter cache.Cache, identityMap IdentityMapRefreshSignaler, issuerHosts authserver.Hosts) *ProcessWorkOSOrganizationEvents {
	revokedTokens := revokedTokenCache{cache: cache.NewTypedObjectCache[chatsessions.RevokedToken](logger.With(attr.SlogCacheNamespace("chat_session_revoked")), cacheAdapter, cache.SuffixNone)}
	return &ProcessWorkOSOrganizationEvents{
		db:            db,
		logger:        logger,
		workosClient:  workosClient,
		identityMap:   identityMap,
		userInfoCache: cache.NewTypedObjectCache[sessions.CachedUserInfo](logger.With(attr.SlogCacheNamespace("user_info")), cacheAdapter, cache.SuffixNone),
		revokedTokens: revokedTokens,
		deliverer:     signins.NewDeliverer(logger, noop.NewMeterProvider(), db, revokedTokens, workosClient, nil),
		flags:         nil,

		newOrganizationDefaultHost: pgtype.Text{String: "", Valid: false},
		issuerHosts:                issuerHosts,
		orgCreations:               nil,
	}
}

// SetSignInEnforcement wires the flags gating sign-in revocation on
// deprovisioning, and the meter provider and epoch store for deliveries.
func (p *ProcessWorkOSOrganizationEvents) SetSignInEnforcement(flags feature.Provider, meterProvider metric.MeterProvider, epochs signins.EpochRaiser) {
	p.flags = flags
	p.deliverer = signins.NewDeliverer(p.logger, meterProvider, p.db, p.revokedTokens, p.workosClient, epochs)
}

// deprovisionRevokes decides whether deprovisioning revokes the member's
// sign-ins. Only an explicit "off" skips it: an unavailable flag decision
// fails closed, because the event cursor advances and the skip would be
// permanent.
func (p *ProcessWorkOSOrganizationEvents) deprovisionRevokes(ctx context.Context, logger *slog.Logger, organizationID string) bool {
	if p.flags == nil {
		logger.WarnContext(ctx, "sign-in enforcement flags not configured; revoking on deprovisioning")
		return true
	}
	evaluation, err := feature.EvaluateFlag(ctx, p.flags, feature.FlagSignInEnforcement, organizationID, nil)
	switch {
	case err != nil:
		logger.WarnContext(ctx, "sign-in enforcement flag unavailable; revoking on deprovisioning", attr.SlogError(err))
		return true
	case evaluation == feature.EvaluationIndeterminate:
		logger.WarnContext(ctx, "sign-in enforcement flag undecided; revoking on deprovisioning")
		return true
	default:
		return evaluation == feature.EvaluationEnabled
	}
}

// SetNewOrganizationDefaultHost sets the default host recorded on
// organizations created from WorkOS events. Unset records none.
func (p *ProcessWorkOSOrganizationEvents) SetNewOrganizationDefaultHost(host pgtype.Text) {
	p.newOrganizationDefaultHost = host
}

// SetOrganizationCreationRecorder wires the counter for organizations created
// from WorkOS events. Unset records none.
func (p *ProcessWorkOSOrganizationEvents) SetOrganizationCreationRecorder(recorder *orgprovision.CreationRecorder) {
	p.orgCreations = recorder
}

func (p *ProcessWorkOSOrganizationEvents) Do(ctx context.Context, params ProcessWorkOSOrganizationEventsParams) (*ProcessWorkOSOrganizationEventsResult, error) {
	workOSOrgID := params.WorkOSOrganizationID
	logger := p.logger.With(attr.SlogWorkOSOrganizationID(workOSOrgID))

	sinceEventID := conv.PtrValOr(params.SinceEventID, "")
	// we don't have information in params on what the last processed event was.
	// Check the database for the last ID.
	if sinceEventID == "" {
		cursor, err := workosrepo.New(p.db).GetOrganizationSyncLastEventID(ctx, workOSOrgID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			// No cursor yet — full sync from the beginning.
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "failed to get organization sync last event ID").LogError(ctx, logger)
		default:
			sinceEventID = cursor
		}
	}

	resp, err := p.workosClient.ListEvents(ctx, events.ListEventsOpts{
		Events: []string{
			string(workos.EventKindOrganizationCreated),
			string(workos.EventKindOrganizationUpdated),
			string(workos.EventKindOrganizationDeleted),

			string(workos.EventKindOrganizationDomainVerified),
			string(workos.EventKindOrganizationDomainDeleted),

			string(workos.EventKindOrganizationRoleCreated),
			string(workos.EventKindOrganizationRoleDeleted),
			string(workos.EventKindOrganizationRoleUpdated),

			string(workos.EventKindOrganizationMembershipCreated),
			string(workos.EventKindOrganizationMembershipUpdated),
			string(workos.EventKindOrganizationMembershipDeleted),

			string(workos.EventKindConnectionActivated),
			string(workos.EventKindConnectionDeactivated),
			string(workos.EventKindConnectionDeleted),

			string(workos.EventKindDirectorySyncActivated),
			string(workos.EventKindDirectorySyncDeleted),
			string(workos.EventKindDirectorySyncUserCreated),
			string(workos.EventKindDirectorySyncUserUpdated),
			string(workos.EventKindDirectorySyncUserDeleted),
			string(workos.EventKindDirectorySyncGroupCreated),
			string(workos.EventKindDirectorySyncGroupUpdated),
			string(workos.EventKindDirectorySyncGroupDeleted),
			string(workos.EventKindDirectorySyncGroupUserAdded),
			string(workos.EventKindDirectorySyncGroupUserRemoved),
		},
		Limit:          workosOrgEventsPageSize,
		After:          sinceEventID,
		OrganizationId: workOSOrgID,
		RangeStart:     "",
		RangeEnd:       "",
	})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "failed to list WorkOS events").LogError(ctx, logger)
	}

	lastEventID, err := p.handlePage(ctx, logger, workOSOrgID, resp.Data)
	if err != nil {
		return nil, err
	}

	return &ProcessWorkOSOrganizationEventsResult{
		SinceEventID: sinceEventID,
		LastEventID:  lastEventID,
		// The WorkOS SDK's ListEventsResponse does not surface a "has more"
		// flag, so a full page is the only signal we have. Trade-off: when the
		// final page is exactly workosOrgEventsPageSize items, we'll trigger
		// one extra run that returns an empty page. The empty-page path is a
		// no-op so this is harmless beyond an extra trace.
		HasMore: len(resp.Data) == workosOrgEventsPageSize,
	}, nil
}

type workosOrgEvent struct {
	ID             string `json:"id"`
	Object         string `json:"object"`
	OrganizationID string `json:"organization_id"`
}

// postCommitEffects describes side effects an event handler requests while
// its transaction is open. The activity runs them after commit, best-effort:
// failures are logged and never retried, so every effect must be safe to lose
// (the database is the source of truth). The zero value requests nothing.
type postCommitEffects struct {
	// updateWorkOSExternalID writes a Speakeasy org ID back to the WorkOS
	// organization's external_id.
	updateWorkOSExternalID *workosOrgExternalIDUpdate
	// invalidateUserInfoCacheUserID is the Speakeasy user ID whose cached user
	// info to drop after a membership was added or removed, so org-access
	// checks observe the change without waiting out the cache TTL.
	invalidateUserInfoCacheUserID string
	// refreshIdentityMap requests an immediate ClickHouse identity map sync
	// because the directory changed (membership added, removed, or
	// deactivated). Safe to lose: the sync schedule delivers the same
	// refresh at its next tick.
	refreshIdentityMap bool
	// revocationDeliveries are the durable JTI and WorkOS session deliveries
	// deprovisioning enqueued; the sweep retries whatever this push misses.
	revocationOrganizationID string
	revocationDeliveries     []uuid.UUID
	revokedSignIns           int
	// revokeSignIns asks the activity to revoke a deprovisioned user's
	// sign-ins inside the event's transaction, when enforcement is on.
	revokeSignIns *signInRevocation
	// createdOrganization is the organization row the event inserted, counted
	// once the transaction commits.
	createdOrganization *orgrepo.OrganizationMetadatum
}

type signInRevocation struct {
	organizationID string
	userID         string
}

func (p *ProcessWorkOSOrganizationEvents) runPostCommitEffects(ctx context.Context, logger *slog.Logger, effects postCommitEffects) {
	if org := effects.createdOrganization; org != nil {
		p.orgCreations.RecordCreated(ctx, *org, "")
	}

	if len(effects.revocationDeliveries) > 0 {
		p.deliverer.DeliverNow(ctx, []string{effects.revocationOrganizationID}, effects.revocationDeliveries)
	}
	signins.RecordRevoked(ctx, signins.RevokeReasonDeprovisioned, effects.revokedSignIns)

	if effects.refreshIdentityMap && p.identityMap != nil {
		if err := p.identityMap.SignalIdentityMapRefresh(ctx); err != nil {
			logger.WarnContext(ctx, "failed to signal identity map refresh", attr.SlogError(err))
		}
	}

	if update := effects.updateWorkOSExternalID; update != nil {
		if err := p.workosClient.UpdateOrganizationExternalID(ctx, update.workosOrgID, update.externalID); err != nil {
			logger.WarnContext(ctx, "failed to update WorkOS organization external ID", attr.SlogError(err))
		}
	}

	if userID := effects.invalidateUserInfoCacheUserID; userID != "" {
		if err := sessions.InvalidateCachedUserInfo(ctx, &p.userInfoCache, userID); err != nil {
			logger.WarnContext(ctx, "failed to invalidate user info cache after membership change",
				attr.SlogError(err),
				attr.SlogUserID(userID),
			)
		}
	}
}

func (p *ProcessWorkOSOrganizationEvents) handlePage(ctx context.Context, logger *slog.Logger, workosOrgID string, page []events.Event) (string, error) {
	var lastEventID string
	for _, event := range page {
		eventLogger := logger.With(
			attr.SlogWorkOSEventID(event.ID),
			attr.SlogWorkOSEventType(event.Event),
		)

		var orgEvent workosOrgEvent
		if err := json.Unmarshal(event.Data, &orgEvent); err != nil {
			return lastEventID, oops.E(oops.CodeUnexpected, err, "failed to unmarshal workos organization event data").LogError(ctx, eventLogger)
		}

		// Resolve the WorkOS organization ID from the payload for logging.
		// organization.* events carry it on .id; organization_role.* events
		// carry it on .organization_id (empty for environment-level roles).
		orgID := conv.Ternary(orgEvent.Object == "organization", orgEvent.ID, orgEvent.OrganizationID)
		if orgID != "" {
			eventLogger = eventLogger.With(attr.SlogWorkOSEventOrganizationID(orgID))
		}

		eventID, err := p.handleEvent(ctx, eventLogger, workosOrgID, event)
		if err != nil {
			return lastEventID, oops.E(oops.CodeUnexpected, err, "failed to handle WorkOS event").LogError(ctx, eventLogger)
		}
		lastEventID = eventID
	}

	return lastEventID, nil
}

// handleEvent applies a single WorkOS event and advances the per-organization
// cursor in the same transaction.
func (p *ProcessWorkOSOrganizationEvents) handleEvent(ctx context.Context, logger *slog.Logger, workosOrgID string, event events.Event) (string, error) {
	dbtx, err := p.db.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("begin transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	if err := workosrepo.New(dbtx).LockOrganizationSync(ctx, workosOrgID); err != nil {
		return "", fmt.Errorf("lock organization event sync: %w", err)
	}
	effects, err := handleOrganizationEvent(ctx, logger, dbtx, workosOrgID, event, p.newOrganizationDefaultHost, p.issuerHosts)
	if err != nil {
		return "", err
	}
	if r := effects.revokeSignIns; r != nil && p.deprovisionRevokes(ctx, logger, r.organizationID) {
		if err := revokeDeprovisionedSignIns(ctx, dbtx, *r, &effects); err != nil {
			return "", err
		}
	}

	if _, err := workosrepo.New(dbtx).SetOrganizationSyncLastEventID(ctx, workosrepo.SetOrganizationSyncLastEventIDParams{
		WorkosOrganizationID: workosOrgID,
		LastEventID:          event.ID,
	}); err != nil {
		return "", fmt.Errorf("set organization sync last event ID: %w", err)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return "", fmt.Errorf("commit transaction: %w", err)
	}

	p.runPostCommitEffects(ctx, logger, effects)

	return event.ID, nil
}

// handleOrganizationEvent dispatches a WorkOS event scoped to a specific
// organization to its handler. Each handler is responsible for the
// ShouldProcessEvent guard against duplicate apply. The returned effects are
// run by the caller after the transaction commits. workosOrgID is the
// organization whose event stream is being processed. newOrganizationDefaultHost
// is recorded on an organization the event creates, whose first MCP sign-in is
// served on issuerHosts.
func handleOrganizationEvent(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, workosOrgID string, event events.Event, newOrganizationDefaultHost pgtype.Text, issuerHosts authserver.Hosts) (postCommitEffects, error) {
	var none postCommitEffects

	switch event.Event {
	case string(workos.EventKindOrganizationCreated), string(workos.EventKindOrganizationUpdated):
		return handleOrganizationUpsert(ctx, logger, dbtx, event, newOrganizationDefaultHost, issuerHosts)
	case string(workos.EventKindOrganizationDeleted):
		return none, handleOrganizationDeleted(ctx, logger, dbtx, event)
	case string(workos.EventKindOrganizationDomainVerified):
		return none, handleOrganizationDomainEvent(ctx, logger, dbtx, workosOrgID, event, true)
	case string(workos.EventKindOrganizationDomainDeleted):
		return none, handleOrganizationDomainEvent(ctx, logger, dbtx, workosOrgID, event, false)
	case string(workos.EventKindOrganizationRoleCreated), string(workos.EventKindOrganizationRoleUpdated):
		return none, handleRoleUpsert(ctx, logger, dbtx, event)
	case string(workos.EventKindOrganizationRoleDeleted):
		return none, handleRoleDeleted(ctx, logger, dbtx, event)
	case string(workos.EventKindOrganizationMembershipCreated), string(workos.EventKindOrganizationMembershipUpdated), string(workos.EventKindOrganizationMembershipDeleted):
		return handleOrganizationMembershipEvent(ctx, logger, dbtx, event)
	case string(workos.EventKindConnectionActivated):
		return none, handleSSOConnectionChange(ctx, logger, dbtx, event, true)
	case string(workos.EventKindConnectionDeactivated), string(workos.EventKindConnectionDeleted):
		return none, handleSSOConnectionChange(ctx, logger, dbtx, event, false)
	case string(workos.EventKindDirectorySyncActivated):
		return none, handleDSyncChange(ctx, logger, dbtx, event, true)
	case string(workos.EventKindDirectorySyncDeleted):
		return none, handleDSyncChange(ctx, logger, dbtx, event, false)
	case string(workos.EventKindDirectorySyncUserCreated), string(workos.EventKindDirectorySyncUserUpdated), string(workos.EventKindDirectorySyncUserDeleted):
		return handleDirectoryUserEvent(ctx, logger, dbtx, event)
	case string(workos.EventKindDirectorySyncGroupCreated), string(workos.EventKindDirectorySyncGroupUpdated), string(workos.EventKindDirectorySyncGroupDeleted):
		return none, handleDirectoryGroupEvent(ctx, logger, dbtx, event)
	case string(workos.EventKindDirectorySyncGroupUserAdded), string(workos.EventKindDirectorySyncGroupUserRemoved):
		return none, handleDirectoryGroupMembershipEvent(ctx, logger, dbtx, event)
	}

	return none, oops.Permanent(fmt.Errorf("unhandled workos organization event type: %s", event.Event))
}

// workosOrganizationEventPayload is the relevant subset of an
// organization.{created,updated,deleted} event payload.
type workosOrganizationEventPayload struct {
	ID         string                     `json:"id"`
	Name       string                     `json:"name"`
	ExternalID string                     `json:"external_id"`
	UpdatedAt  time.Time                  `json:"updated_at"`
	Domains    []workosOrganizationDomain `json:"domains"`
}

type workosOrganizationDomain struct {
	Domain string                         `json:"domain"`
	State  workos.OrganizationDomainState `json:"state"`
}

// domainPolicy returns the domains listed on the event. The payload carries
// every domain on the organization, so its verified domains are the full
// list, not a delta.
func (p workosOrganizationEventPayload) domainPolicy() *workos.OrganizationDomainPolicy {
	domains := make([]workos.OrganizationDomain, 0, len(p.Domains))
	for _, d := range p.Domains {
		domains = append(domains, workos.OrganizationDomain{Domain: d.Domain, State: d.State})
	}
	return &workos.OrganizationDomainPolicy{Domains: domains}
}

type workosOrgExternalIDUpdate struct {
	workosOrgID string
	externalID  string
}

// workosOrganizationSyncActor is who an organization the WorkOS mirror
// creates is attributed to.
var workosOrganizationSyncActor = urn.NewSystemPrincipal("workos-organization-sync")

type resolvedWorkOSOrganization struct {
	row                   orgrepo.OrganizationMetadatum
	organizationID        string
	isNew                 bool
	needsExternalIDUpdate bool
}

// handleOrganizationUpsert applies an organization.created or
// organization.updated event. The mapping rules are:
//
//   - workos_id is authoritative first: if a Speakeasy org already points at this
//     WorkOS org, update that row.
//   - otherwise, WorkOS external_id is the Speakeasy org ID to link/update.
//   - if WorkOS external_id points at no Speakeasy org, create/link that local row
//     using WorkOS external_id as the Speakeasy org ID.
//   - if WorkOS has no external_id, derive a deterministic Speakeasy org ID from the
//     WorkOS org ID, create/link that local row, then write the derived ID back
//     to WorkOS after the DB transaction commits.
//
// WorkOS owns name/workos_id/cursor metadata, but never updates an existing
// Speakeasy slug. New org slugs are chosen once and uniqued locally.
func handleOrganizationUpsert(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, newOrganizationDefaultHost pgtype.Text, issuerHosts authserver.Hosts) (postCommitEffects, error) {
	var effects postCommitEffects

	var payload workosOrganizationEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return effects, oops.Permanent(fmt.Errorf("unmarshal organization event payload: %w", err))
	}

	repo := orgrepo.New(dbtx)

	resolved, err := resolveOrgForWorkOSEvent(ctx, repo, payload)
	switch {
	case err != nil:
		return effects, err
	case resolved.isNew:
		created, inserted, err := createOrganizationFromWorkOSEvent(ctx, repo, payload, event.ID, resolved.organizationID, newOrganizationDefaultHost)
		if err != nil {
			return effects, err
		}
		if inserted {
			effects.createdOrganization = &created
		}
		tx, ok := dbtx.(pgx.Tx)
		if !ok {
			return effects, fmt.Errorf("seed organization default entitlements requires a transaction")
		}
		if err := productfeatures.SeedNewOrganizationDefaultsTx(ctx, tx, resolved.organizationID); err != nil {
			return effects, fmt.Errorf("seed organization default entitlements for organization %q from workos event: %w", payload.ID, err)
		}
		if err := authz.SeedPersonalAuthClientDefaultTx(ctx, tx, resolved.organizationID); err != nil {
			return effects, fmt.Errorf("seed auth client defaults for organization %q from workos event: %w", payload.ID, err)
		}
		if err := usersessions.ProvisionNewOrganizationIssuerTx(ctx, tx, audit.NewLogger(), issuerHosts, resolved.organizationID, workosOrganizationSyncActor, nil); err != nil {
			return effects, fmt.Errorf("provision organization user session issuer for organization %q from workos event: %w", payload.ID, err)
		}
	default:
		tx, ok := dbtx.(pgx.Tx)
		if !ok {
			return effects, fmt.Errorf("arbitrate WorkOS organization update requires a transaction")
		}
		if _, err := adminrepo.New(tx).LockOrganizationAccess(ctx, resolved.organizationID); err != nil {
			return effects, fmt.Errorf("lock WorkOS organization update: %w", err)
		}
		// Resolve again under the metadata lock: a concurrent relink or deletion
		// may have changed the link and cursor since the initial lookup.
		current, err := resolveOrgForWorkOSEvent(ctx, repo, payload)
		if err != nil {
			return effects, err
		}
		if current.isNew || current.organizationID != resolved.organizationID {
			return effects, orglifecycle.ErrConflict
		}
		resolved = current
		state, err := orglifecycle.GetTx(ctx, tx, resolved.organizationID)
		if err != nil {
			return effects, fmt.Errorf("get organization lifecycle for WorkOS update: %w", err)
		}
		if state.State == "purge_in_progress" || state.State == "purged" || !shouldApplyOrganizationEvent(resolved.row, payload, event.ID) {
			return effects, nil
		}
		// Only an accepted external_id replacement can retire deletion of the
		// previous link. Same-link events cannot undo deletion evidence.
		if resolved.row.WorkosID.Valid && resolved.row.WorkosID.String != "" && resolved.row.WorkosID.String != payload.ID && payload.ExternalID == resolved.organizationID {
			if err := orglifecycle.ApplySourceChangeTx(ctx, tx, resolved.organizationID, "workos_relinked", workosOrganizationSyncActor, audit.NewLogger()); err != nil {
				return effects, fmt.Errorf("apply WorkOS organization relink: %w", err)
			}
		}
		if err := updateOrganizationFromWorkOSEvent(ctx, repo, resolved.row, payload, event.ID); err != nil {
			return effects, err
		}
	}

	// Reconcile the built-in roles and grants for any org this event touches.
	// Seeding is idempotent and preserves existing grants.
	if err := authz.SeedSystemRoleGrantsTx(ctx, dbtx, resolved.organizationID); err != nil {
		return effects, fmt.Errorf("provision access defaults for organization %q from workos event: %w", payload.ID, err)
	}

	if !resolved.isNew && resolved.row.Name != payload.Name && shouldApplyOrganizationEvent(resolved.row, payload, event.ID) {
		tx, ok := dbtx.(pgx.Tx)
		if !ok {
			return effects, fmt.Errorf("lock renamed organization package content requires a transaction")
		}
		if err := plugins.LockOrganizationPluginPackageContent(ctx, tx, resolved.organizationID); err != nil {
			return effects, fmt.Errorf("lock renamed organization package content: %w", err)
		}
	}

	if resolved.needsExternalIDUpdate {
		// The WorkOS write happens after commit so the remote external_id
		// never points at an org row that failed to persist locally.
		effects.updateWorkOSExternalID = &workosOrgExternalIDUpdate{workosOrgID: payload.ID, externalID: resolved.organizationID}
	}
	return effects, nil
}

func resolveOrgForWorkOSEvent(ctx context.Context, repo *orgrepo.Queries, payload workosOrganizationEventPayload) (resolvedWorkOSOrganization, error) {
	row, err := repo.GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.ID))
	switch {
	case err == nil:
		return resolvedWorkOSOrganization{
			row:                   row,
			organizationID:        row.ID,
			isNew:                 false,
			needsExternalIDUpdate: payload.ExternalID == "",
		}, nil
	case errors.Is(err, pgx.ErrNoRows):
		// Resolve below by external_id or by a deterministic ID derived from
		// the WorkOS org ID.
	default:
		return resolvedWorkOSOrganization{}, fmt.Errorf("get organization for workos id %q: %w", payload.ID, err)
	}

	organizationID := payload.ExternalID
	needsExternalIDUpdate := false
	if organizationID == "" {
		organizationID = orgid.FromWorkOSID(payload.ID)
		needsExternalIDUpdate = true
	}

	row, err = repo.GetOrganizationMetadata(ctx, organizationID)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		var newRow orgrepo.OrganizationMetadatum
		return resolvedWorkOSOrganization{
			row:                   newRow,
			organizationID:        organizationID,
			isNew:                 true,
			needsExternalIDUpdate: needsExternalIDUpdate,
		}, nil
	case err != nil:
		return resolvedWorkOSOrganization{}, fmt.Errorf("get organization metadata %q: %w", organizationID, err)
	default:
		return resolvedWorkOSOrganization{
			row:                   row,
			organizationID:        organizationID,
			isNew:                 false,
			needsExternalIDUpdate: needsExternalIDUpdate,
		}, nil
	}
}

// createOrganizationFromWorkOSEvent inserts the organization row an event
// describes. It reports false when the event is not applied.
func createOrganizationFromWorkOSEvent(ctx context.Context, repo *orgrepo.Queries, payload workosOrganizationEventPayload, eventID string, organizationID string, defaultHost pgtype.Text) (orgrepo.OrganizationMetadatum, bool, error) {
	// A zero row makes the normal cursor check accept genuine creates while
	// keeping the create path consistent if a row appears between resolve and
	// insert.
	var newRow orgrepo.OrganizationMetadatum
	if !shouldApplyOrganizationEvent(newRow, payload, eventID) {
		return newRow, false, nil
	}

	// Seeded with the WorkOS organization ID rather than randomness so the
	// advisory-lock key below is the same across duplicate deliveries.
	slug, err := orgslug.StableBase(payload.Name, payload.ID)
	if err != nil {
		return newRow, false, fmt.Errorf("derive slug for WorkOS organization %q: %w", payload.ID, err)
	}
	if err := repo.LockOrganizationSlug(ctx, slug); err != nil {
		return newRow, false, fmt.Errorf("lock organization slug %q: %w", slug, err)
	}
	uniqueSlug, err := orgslug.FindUnique(ctx, repo, slug)
	if err != nil {
		return newRow, false, fmt.Errorf("find unique slug for workos organization %q: %w", payload.ID, err)
	}

	created, err := repo.CreateOrganizationMetadataFromWorkOS(ctx, orgrepo.CreateOrganizationMetadataFromWorkOSParams{
		ID:                organizationID,
		Name:              payload.Name,
		Slug:              uniqueSlug,
		WorkosID:          conv.ToPGText(payload.ID),
		WorkosUpdatedAt:   conv.ToPGTimestamptz(payload.UpdatedAt),
		WorkosLastEventID: conv.ToPGText(eventID),
		VerifiedDomains:   payload.domainPolicy().VerifiedDomains(),
		DefaultHost:       defaultHost,
	})
	if err != nil {
		return newRow, false, fmt.Errorf("create organization %q from workos event: %w", payload.ID, err)
	}

	return created, true, nil
}

func updateOrganizationFromWorkOSEvent(ctx context.Context, repo *orgrepo.Queries, row orgrepo.OrganizationMetadatum, payload workosOrganizationEventPayload, eventID string) error {
	if !shouldApplyOrganizationEvent(row, payload, eventID) {
		return nil
	}

	_, err := repo.UpdateOrganizationMetadataFromWorkOS(ctx, orgrepo.UpdateOrganizationMetadataFromWorkOSParams{
		ID:                row.ID,
		Name:              payload.Name,
		WorkosID:          conv.ToPGText(payload.ID),
		WorkosUpdatedAt:   conv.ToPGTimestamptz(payload.UpdatedAt),
		WorkosLastEventID: conv.ToPGText(eventID),
		VerifiedDomains:   payload.domainPolicy().VerifiedDomains(),
	})
	if err != nil {
		return fmt.Errorf("update organization %q from workos event: %w", payload.ID, err)
	}

	return nil
}

func shouldApplyOrganizationEvent(row orgrepo.OrganizationMetadatum, payload workosOrganizationEventPayload, eventID string) bool {
	sameWorkOSLink := !row.WorkosID.Valid || row.WorkosID.String == "" || row.WorkosID.String == payload.ID
	if !sameWorkOSLink && payload.ExternalID != row.ID {
		// A derived ID can resolve a row, but only an explicit external_id
		// match authorizes replacing its existing WorkOS link.
		return false
	}
	// WorkOS event IDs are time-ordered across organization streams. Keep
	// the current link's freshness boundary when considering a replacement,
	// including the cursor retained by deletion. A former link's historical
	// external_id match must not overwrite a newer link or clear its deletion.

	var lastEventID *string
	if row.WorkosLastEventID.Valid {
		lastEventID = &row.WorkosLastEventID.String
	}
	var rowUpdatedAt *time.Time
	if row.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &row.WorkosUpdatedAt.Time
	}
	return ShouldProcessEvent(lastEventID, rowUpdatedAt, eventID, payload.UpdatedAt)
}

func handleOrganizationDeleted(ctx context.Context, logger *slog.Logger, dbtx pgx.Tx, event events.Event) error {
	var payload workosOrganizationEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(fmt.Errorf("unmarshal organization delete event payload: %w", err))
	}

	repo := orgrepo.New(dbtx)
	row, err := repo.GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.ID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "skipping organization delete for unknown org", attr.SlogWorkOSOrganizationID(payload.ID))
		return nil
	case err != nil:
		return fmt.Errorf("get organization by workos id %q: %w", payload.ID, err)
	}

	// Serialize with admission and restoration before deciding or writing.
	locked, err := adminrepo.New(dbtx).LockOrganizationAccess(ctx, row.ID)
	if err != nil {
		return fmt.Errorf("lock deleted organization: %w", err)
	}
	// Re-read event ordering after acquiring the canonical lock.
	row, err = repo.GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.ID))
	if err != nil {
		return fmt.Errorf("reload deleted organization: %w", err)
	}

	var lastEventID *string
	if row.WorkosLastEventID.Valid {
		lastEventID = &row.WorkosLastEventID.String
	}
	var rowUpdatedAt *time.Time
	if row.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &row.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(lastEventID, rowUpdatedAt, event.ID, payload.UpdatedAt) {
		return nil
	}

	if _, err := repo.DisableOrganizationByWorkosID(ctx, orgrepo.DisableOrganizationByWorkosIDParams{
		WorkosID:          conv.ToPGText(payload.ID),
		WorkosLastEventID: conv.ToPGText(event.ID),
	}); err != nil {
		return fmt.Errorf("disable organization %q: %w", payload.ID, err)
	}

	ctx = contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))
	actor := urn.NewSystemPrincipal("workos")
	actorName := "WorkOS"
	auditLogger := audit.NewLogger()
	if err := orgexecution.SuspendTx(ctx, dbtx, auditLogger, row.ID, actor, &actorName); err != nil {
		return fmt.Errorf("suspend deleted organization execution: %w", err)
	}
	if !locked.DisabledAt.Valid {
		disabled, err := repo.GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.ID))
		if err != nil {
			return fmt.Errorf("read deleted organization: %w", err)
		}
		if err := auditLogger.LogOrganizationDisabled(ctx, dbtx, audit.LogOrganizationAccessEvent{
			OrganizationID: row.ID, Actor: actor, ActorDisplayName: &actorName, ActorSlug: nil,
			OrganizationName: row.Name, OrganizationSlug: row.Slug,
			OrganizationSnapshotBefore: &audit.OrganizationAccessSnapshot{DisabledAt: nil},
			OrganizationSnapshotAfter:  &audit.OrganizationAccessSnapshot{DisabledAt: &disabled.DisabledAt.Time},
		}); err != nil {
			return fmt.Errorf("audit WorkOS organization disablement: %w", err)
		}
	}
	return nil
}

// workosRoleEventPayload is the relevant subset of an organization_role.*
// event payload. OrganizationID is empty for environment-level roles.
type workosRoleEventPayload struct {
	OrganizationID string     `json:"organization_id"`
	Slug           string     `json:"slug"`
	Name           string     `json:"name"`
	Description    string     `json:"description"`
	Type           string     `json:"type"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	DeletedAt      *time.Time `json:"deleted_at"`
}

// handleRoleUpsert applies an organization_role.created or
// organization_role.updated event.
func handleRoleUpsert(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event) error {
	var payload workosRoleEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(fmt.Errorf("unmarshal role event payload: %w", err))
	}

	return upsertOrganizationRole(ctx, logger, dbtx, event, payload)
}

func upsertOrganizationRole(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, payload workosRoleEventPayload) error {
	org, err := orgrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "skipping role event for unknown organization", attr.SlogWorkOSOrganizationID(payload.OrganizationID))
		return nil
	case err != nil:
		return fmt.Errorf("get organization by workos id %q: %w", payload.OrganizationID, err)
	}

	repo := accessrepo.New(dbtx)
	existing, err := repo.GetOrganizationRoleBySlug(ctx, accessrepo.GetOrganizationRoleBySlugParams{
		OrganizationID: org.ID,
		WorkosSlug:     payload.Slug,
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("get organization role %q: %w", payload.Slug, err)
	}

	var lastEventID *string
	if existing.WorkosLastEventID.Valid {
		lastEventID = &existing.WorkosLastEventID.String
	}
	var rowUpdatedAt *time.Time
	if existing.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &existing.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(lastEventID, rowUpdatedAt, event.ID, payload.UpdatedAt) {
		return nil
	}

	if _, err := repo.UpsertOrganizationRole(ctx, accessrepo.UpsertOrganizationRoleParams{
		OrganizationID:    org.ID,
		WorkosSlug:        payload.Slug,
		WorkosName:        payload.Name,
		WorkosDescription: conv.ToPGTextEmpty(payload.Description),
		WorkosCreatedAt:   conv.ToPGTimestamptz(payload.CreatedAt),
		WorkosUpdatedAt:   conv.ToPGTimestamptz(payload.UpdatedAt),
		WorkosLastEventID: conv.ToPGText(event.ID),
	}); err != nil {
		return fmt.Errorf("upsert organization role %q: %w", payload.Slug, err)
	}

	return nil
}

func handleRoleDeleted(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event) error {
	var payload workosRoleEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(fmt.Errorf("unmarshal role delete event payload: %w", err))
	}

	deletedAt := payload.DeletedAt
	if deletedAt == nil || deletedAt.IsZero() {
		deletedAt = &event.CreatedAt
	}

	org, err := orgrepo.New(dbtx).GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "skipping role delete for unknown organization", attr.SlogWorkOSOrganizationID(payload.OrganizationID))
		return nil
	case err != nil:
		return fmt.Errorf("get organization by workos id %q: %w", payload.OrganizationID, err)
	}

	repo := accessrepo.New(dbtx)
	existing, err := repo.GetOrganizationRoleBySlug(ctx, accessrepo.GetOrganizationRoleBySlugParams{
		OrganizationID: org.ID,
		WorkosSlug:     payload.Slug,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("get organization role %q: %w", payload.Slug, err)
	}

	var lastEventID *string
	if existing.WorkosLastEventID.Valid {
		lastEventID = &existing.WorkosLastEventID.String
	}
	var rowUpdatedAt *time.Time
	if existing.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &existing.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(lastEventID, rowUpdatedAt, event.ID, payload.UpdatedAt) {
		return nil
	}

	if _, err := repo.MarkOrganizationRoleDeleted(ctx, accessrepo.MarkOrganizationRoleDeletedParams{
		OrganizationID:    org.ID,
		WorkosSlug:        payload.Slug,
		WorkosDeletedAt:   conv.ToPGTimestamptz(*deletedAt),
		WorkosLastEventID: conv.ToPGText(event.ID),
	}); err != nil {
		return fmt.Errorf("mark organization role %q deleted: %w", payload.Slug, err)
	}

	rolePrincipal := urn.NewPrincipal(urn.PrincipalTypeRole, "organization:"+existing.ID.String())
	if err := pluginassignments.RemoveDeletedRole(ctx, dbtx, audit.NewLogger(), pluginassignments.RoleDeletion{
		OrganizationID:   org.ID,
		PrincipalURN:     rolePrincipal.String(),
		Actor:            urn.NewSystemPrincipal("workos-role-sync"),
		ActorDisplayName: nil,
	}); err != nil {
		return fmt.Errorf("delete plugin assignments for role %q: %w", payload.Slug, err)
	}

	if err := authz.DeleteRoleGrants(ctx, repo, org.ID, rolePrincipal.String()); err != nil {
		return fmt.Errorf("delete grants for role %q: %w", payload.Slug, err)
	}

	return nil
}

// workosOrganizationDomainEventPayload is the relevant subset of an
// organization_domain.* event payload. WorkOS either nests the Organization
// Domain object under organization_domain or sends it as the payload itself,
// so both shapes are read.
type workosOrganizationDomainEventPayload struct {
	OrganizationDomain struct {
		OrganizationID string `json:"organization_id"`
		Domain         string `json:"domain"`
	} `json:"organization_domain"`
	OrganizationID string `json:"organization_id"`
	Domain         string `json:"domain"`
}

// handleOrganizationDomainEvent applies a WorkOS organization_domain.verified
// (verified is true) or organization_domain.deleted (verified is false) event.
// Each event describes one domain, so it adds that domain to verified_domains
// or removes it, and leaves the other domains as they are. workosOrgID is the
// organization whose event stream is being processed.
func handleOrganizationDomainEvent(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, workosOrgID string, event events.Event, verified bool) error {
	var payload workosOrganizationDomainEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(fmt.Errorf("unmarshal organization domain event payload: %w", err))
	}

	domain := workos.NormalizeDomain(conv.Default(payload.OrganizationDomain.Domain, payload.Domain))
	if domain == "" {
		logger.WarnContext(ctx, "skipping organization domain event without a domain", attr.SlogWorkOSOrganizationID(workosOrgID))
		return nil
	}

	eventOrgID := conv.Default(payload.OrganizationDomain.OrganizationID, payload.OrganizationID)
	if eventOrgID != "" && eventOrgID != workosOrgID {
		logger.WarnContext(ctx, "skipping organization domain event for a different organization",
			attr.SlogWorkOSOrganizationID(workosOrgID),
			attr.SlogWorkOSEventOrganizationID(eventOrgID),
		)
		return nil
	}

	repo := orgrepo.New(dbtx)
	org, err := repo.GetOrganizationByWorkosID(ctx, conv.ToPGText(workosOrgID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "skipping organization domain event for unknown organization", attr.SlogWorkOSOrganizationID(workosOrgID))
		return nil
	case err != nil:
		return fmt.Errorf("get organization by workos id %q: %w", workosOrgID, err)
	}

	var lastEventID *string
	if org.WorkosLastEventID.Valid {
		lastEventID = &org.WorkosLastEventID.String
	}
	var rowUpdatedAt *time.Time
	if org.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &org.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(lastEventID, rowUpdatedAt, event.ID, event.CreatedAt) {
		return nil
	}

	if verified {
		if err := repo.AddVerifiedDomainByWorkosID(ctx, orgrepo.AddVerifiedDomainByWorkosIDParams{
			Domain:            domain,
			WorkosLastEventID: conv.ToPGText(event.ID),
			WorkosID:          conv.ToPGText(workosOrgID),
		}); err != nil {
			return fmt.Errorf("add verified domain for workos org %q: %w", workosOrgID, err)
		}
	} else {
		if err := repo.RemoveVerifiedDomainByWorkosID(ctx, orgrepo.RemoveVerifiedDomainByWorkosIDParams{
			Domain:            domain,
			WorkosLastEventID: conv.ToPGText(event.ID),
			WorkosID:          conv.ToPGText(workosOrgID),
		}); err != nil {
			return fmt.Errorf("remove verified domain for workos org %q: %w", workosOrgID, err)
		}
	}

	return nil
}

// workosConnectionEventPayload is the relevant subset of a connection.* event payload.
type workosConnectionEventPayload struct {
	OrganizationID string `json:"organization_id"`
}

// handleSSOConnectionChange sets sso_enabled on the organization when a WorkOS
// connection.activated, connection.deactivated, or connection.deleted event is received.
func handleSSOConnectionChange(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, enabled bool) error {
	var payload workosConnectionEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(fmt.Errorf("unmarshal connection event payload: %w", err))
	}

	if payload.OrganizationID == "" {
		logger.WarnContext(ctx, "skipping connection event with empty organization_id")
		return nil
	}

	repo := orgrepo.New(dbtx)
	org, err := repo.GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "skipping connection event for unknown organization", attr.SlogWorkOSOrganizationID(payload.OrganizationID))
		return nil
	case err != nil:
		return fmt.Errorf("get organization by workos id %q: %w", payload.OrganizationID, err)
	}

	var lastEventID *string
	if org.WorkosLastEventID.Valid {
		lastEventID = &org.WorkosLastEventID.String
	}
	var rowUpdatedAt *time.Time
	if org.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &org.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(lastEventID, rowUpdatedAt, event.ID, event.CreatedAt) {
		return nil
	}

	if err := repo.SetSSOEnabled(ctx, orgrepo.SetSSOEnabledParams{
		Enabled:           pgtype.Bool{Bool: enabled, Valid: true},
		WorkosID:          conv.ToPGText(payload.OrganizationID),
		WorkosLastEventID: conv.ToPGText(event.ID),
	}); err != nil {
		return fmt.Errorf("set sso_enabled=%v for workos org %q: %w", enabled, payload.OrganizationID, err)
	}

	logger.InfoContext(ctx, "updated sso_enabled from connection event",
		attr.SlogWorkOSSSOEnabled(enabled),
		attr.SlogWorkOSOrganizationID(payload.OrganizationID),
	)
	return nil
}

// workosDSyncEventPayload is the relevant subset of a dsync.* event payload.
type workosDSyncEventPayload struct {
	ID             string `json:"id"`
	OrganizationID string `json:"organization_id"`
}

// handleDSyncChange sets scim_enabled on the organization when a WorkOS
// dsync.activated or dsync.deleted event is received.
func handleDSyncChange(ctx context.Context, logger *slog.Logger, dbtx database.DBTX, event events.Event, enabled bool) error {
	var payload workosDSyncEventPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return oops.Permanent(fmt.Errorf("unmarshal dsync event payload: %w", err))
	}

	if payload.OrganizationID == "" {
		logger.WarnContext(ctx, "skipping dsync event with empty organization_id")
		return nil
	}
	if !enabled && payload.ID == "" {
		return oops.Permanent(fmt.Errorf("directory deletion payload missing id"))
	}

	repo := orgrepo.New(dbtx)
	org, err := repo.GetOrganizationByWorkosID(ctx, conv.ToPGText(payload.OrganizationID))
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		logger.DebugContext(ctx, "skipping dsync event for unknown organization", attr.SlogWorkOSOrganizationID(payload.OrganizationID))
		return nil
	case err != nil:
		return fmt.Errorf("get organization by workos id %q: %w", payload.OrganizationID, err)
	}

	var lastEventID *string
	if org.WorkosLastEventID.Valid {
		lastEventID = &org.WorkosLastEventID.String
	}
	var rowUpdatedAt *time.Time
	if org.WorkosUpdatedAt.Valid {
		rowUpdatedAt = &org.WorkosUpdatedAt.Time
	}
	if !ShouldProcessEvent(lastEventID, rowUpdatedAt, event.ID, event.CreatedAt) {
		return nil
	}

	if !enabled {
		dirQueries := directoryrepo.New(dbtx)
		if _, err := dirQueries.DeleteDirectoryUsersByDirectoryID(ctx, directoryrepo.DeleteDirectoryUsersByDirectoryIDParams{
			OrganizationID:    org.ID,
			DirectoryID:       payload.ID,
			WorkosDeletedAt:   conv.ToPGTimestamptz(event.CreatedAt),
			WorkosLastEventID: conv.ToPGText(event.ID),
		}); err != nil {
			return fmt.Errorf("deactivate deleted directory users: %w", err)
		}
		if _, err := dirQueries.DeleteDirectoryGroupsByDirectoryID(ctx, directoryrepo.DeleteDirectoryGroupsByDirectoryIDParams{
			OrganizationID:    org.ID,
			DirectoryID:       payload.ID,
			WorkosDeletedAt:   conv.ToPGTimestamptz(event.CreatedAt),
			WorkosLastEventID: conv.ToPGText(event.ID),
		}); err != nil {
			return fmt.Errorf("deactivate deleted directory groups: %w", err)
		}
	}

	if err := repo.SetSCIMEnabled(ctx, orgrepo.SetSCIMEnabledParams{
		Enabled:           pgtype.Bool{Bool: enabled, Valid: true},
		WorkosID:          conv.ToPGText(payload.OrganizationID),
		WorkosLastEventID: conv.ToPGText(event.ID),
	}); err != nil {
		return fmt.Errorf("set scim_enabled=%v for workos org %q: %w", enabled, payload.OrganizationID, err)
	}

	logger.InfoContext(ctx, "updated scim_enabled from dsync event",
		attr.SlogWorkOSSCIMEnabled(enabled),
		attr.SlogWorkOSOrganizationID(payload.OrganizationID),
	)
	return nil
}

// ShouldProcessEvent decides whether a WorkOS event should be applied to a
// row, guarding against duplicate-apply when the sync replays history (e.g.
// reconcile schedule overlapping with webhook delivery, or a manual
// backfill).
//
// Algorithm:
//
//   - If the row has no recorded last_event_id, it has not yet been touched
//     by an event-driven update. Use the row's workos_updated_at as the
//     baseline: apply the event only if its payload's updated_at is at least
//     as recent as the row.
//   - Otherwise, compare event IDs lexicographically. WorkOS event IDs are
//     time-ordered (ULIDs), so a strictly greater ID means the event is
//     newer than the last one we applied.
//
// Inputs are nilable to model NULL columns directly.
func ShouldProcessEvent(rowLastEventID *string, rowWorkOSUpdatedAt *time.Time, eventID string, eventUpdatedAt time.Time) bool {
	if rowLastEventID == nil || *rowLastEventID == "" {
		if rowWorkOSUpdatedAt == nil {
			return true
		}
		return !eventUpdatedAt.Before(*rowWorkOSUpdatedAt)
	}
	return eventID > *rowLastEventID
}

// revokedTokenCache writes the same revocation entries as chatsessions.Manager.
type revokedTokenCache struct {
	cache cache.TypedCacheObject[chatsessions.RevokedToken]
}

func (c revokedTokenCache) RevokeToken(ctx context.Context, jti string) error {
	if err := c.cache.Store(ctx, chatsessions.RevokedToken{JTI: jti, RevokedAt: time.Now()}); err != nil {
		return fmt.Errorf("store revoked token: %w", err)
	}
	return nil
}

// SweepSignInRevocations retries one batch of pending sign-in
// revocation deliveries and returns how many it claimed.
func (p *ProcessWorkOSOrganizationEvents) SweepSignInRevocations(ctx context.Context) (int, error) {
	n, err := p.deliverer.Sweep(ctx)
	if err != nil {
		return 0, fmt.Errorf("sweep sign-in revocation deliveries: %w", err)
	}
	return n, nil
}
