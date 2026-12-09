package keys

import (
	"cmp"
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/feature"
	"github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/staff"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// IdleAPIKeyWindowDays is how long a key must go unused, counted from its
	// creation and from its last use, before the idle key revocation job
	// revokes it. A key that expires within the same window is left to expire.
	IdleAPIKeyWindowDays = auth.IdleAPIKeyWindowDays

	idleAPIKeyRevokerComponent = auth.IdleAPIKeyRevokerComponent
)

// idleAPIKeyRevokerDisplayName is the reason the audit log shows as the actor
// of each revocation, so an admin sees why a key stopped working rather than a
// bare "Speakeasy". The api_keys row has no reason column; this entry is the
// record of why.
var idleAPIKeyRevokerDisplayName = fmt.Sprintf("Revoked automatically after %d days without use", IdleAPIKeyWindowDays)

// IdleAPIKeyFlagMaxAge bounds how old the flag definitions behind a decision
// to revoke may be. PostHog keeps serving cached definitions when refreshes
// fail, so without a bound an organization switched to a dry run during an
// outage would still have its keys revoked.
const IdleAPIKeyFlagMaxAge = 5 * time.Minute

// IdleAPIKeyRevocation revokes API keys older than IdleAPIKeyWindowDays that
// were never used and, in free and internal organizations, keys unused for
// that window. A paid organization's key that was used at some point stays.
// The rule is documented on the CountIdleAPIKeysByOrganization query. An
// organization's keys are revoked by default. The run is a dry run for an
// organization, logging the keys it would revoke and changing nothing, while
// the feature.FlagIdleAPIKeyRevocationDryRun kill switch is on for it, and
// also when the switch cannot be confirmed from fresh local flag definitions.
type IdleAPIKeyRevocation struct {
	DB     *pgxpool.Pool
	Audit  *audit.Logger
	Flags  feature.Provider
	Logger *slog.Logger

	// InternalOrganization is the deployment's Speakeasy staff organization.
	// Like a free organization, its keys are revoked once unused for the
	// window. The zero value matches no organization.
	InternalOrganization staff.Organization

	// PageSize bounds the keys one query lists and one transaction revokes.
	// A run works through every idle key, one page at a time.
	PageSize int32

	// TimeBudget bounds how long a run spends on organizations, so slow flag
	// lookups end the run cleanly before the activity times out. The order
	// of organizations changes daily, so the rest are reached on later days.
	TimeBudget time.Duration

	// ReportBudget bounds the recounts and dry-run log lines that follow
	// revocation, so a slow query there cannot hold the run past its activity
	// timeout and lose the report of keys already revoked. Reporting that
	// runs out of time is skipped.
	ReportBudget time.Duration

	// Now reads the clock the time budget is measured on. Nil means
	// time.Now.
	Now func() time.Time

	// ListRevokedKeys makes the report list every key the run revoked. The
	// scheduled run leaves it off so its workflow result stays small.
	ListRevokedKeys bool
}

func (r IdleAPIKeyRevocation) now() time.Time {
	if r.Now == nil {
		return time.Now()
	}
	return r.Now()
}

// IdleAPIKeyRevocationReport counts what one run did.
type IdleAPIKeyRevocationReport struct {
	// Revoked counts keys revoked in enforcing organizations.
	Revoked int

	// DryRun counts idle keys in dry-run organizations, which the run would
	// have revoked.
	DryRun int

	// OutOfTime reports that the run stopped at TimeBudget, so idle keys
	// may remain for the next run.
	OutOfTime bool

	// RevokedKeys lists the keys revoked, in the order they were revoked,
	// when ListRevokedKeys is set.
	RevokedKeys []RevokedIdleAPIKey
}

// RevokedIdleAPIKey describes one key a run revoked. It never holds the key
// itself.
type RevokedIdleAPIKey struct {
	OrganizationID   string
	OrganizationSlug string
	OrganizationName string
	ID               uuid.UUID
	Name             string
	KeyPrefix        string
	ProjectID        uuid.NullUUID
	CreatedAt        time.Time
	LastUsedAt       *time.Time
	ExpiresAt        *time.Time
}

// Run counts idle keys per organization and handles one organization at a
// time, in an order that changes daily: a dry-run organization is counted and
// logged; an enforcing one has every idle key revoked, oldest first, PageSize
// keys per transaction, with the kill switch checked again before each
// transaction. Only TimeBudget stops a run early. An organization switched to a dry run mid-revocation is
// recounted, and per-key dry-run lines are logged, only after every enforcing
// organization, so reporting never holds up revocations, and a failed count
// only warns. Reporting gets its own ReportBudget, after which it is skipped.
// A later run never revokes a key twice: revoked keys are no longer idle and
// the revoke query checks the rule again.
func (r IdleAPIKeyRevocation) Run(ctx context.Context) (IdleAPIKeyRevocationReport, error) {
	started := r.now()
	var report IdleAPIKeyRevocationReport
	if r.PageSize <= 0 {
		return report, fmt.Errorf("idle api key revocation page size must be positive, got %d", r.PageSize)
	}
	queries := repo.New(r.DB)

	organizations, err := queries.CountIdleAPIKeysByOrganization(ctx, repo.CountIdleAPIKeysByOrganizationParams{
		IdleDays:               IdleAPIKeyWindowDays,
		InternalOrganizationID: r.InternalOrganization.ID(),
		OrganizationID:         pgtype.Text{String: "", Valid: false},
		AsOf:                   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
	})
	if err != nil {
		return report, fmt.Errorf("count idle api keys: %w", err)
	}
	shuffleForDay(organizations, started)

	deadline := started.Add(r.TimeBudget)
	// A batch started before the deadline must finish by the time reporting
	// would, so a stalled one cannot hold the run past its activity timeout.
	writeCtx, cancelWrites := context.WithDeadline(ctx, deadline.Add(r.ReportBudget))
	defer cancelWrites()
	// dryRun holds organizations counted as a dry run; switchedToDryRun those
	// that became a dry run mid-revocation, counted once enforcement is done.
	var dryRun, switchedToDryRun []string
	for _, organization := range organizations {
		if err := canceled(ctx); err != nil {
			return report, err
		}
		if !r.now().Before(deadline) {
			report.OutOfTime = true
			r.Logger.WarnContext(ctx, "idle api key revocation ran out of time; the rest waits for the next run")
			break
		}
		if !r.enforced(writeCtx, organization.OrganizationID, organization.OrganizationSlug.String) {
			dryRun = append(dryRun, organization.OrganizationID)
			r.countDryRun(ctx, &report, organization.OrganizationID, int(organization.IdleKeys))
			continue
		}
		// Each committed page is counted, and listed when asked, as it
		// commits, so a run holds at most one page of rows at a time.
		stop, err := r.revokeOrganization(writeCtx, queries, organization, deadline, func(batch []repo.ApiKey) {
			report.Revoked += len(batch)
			if r.ListRevokedKeys {
				report.RevokedKeys = append(report.RevokedKeys, revokedIdleAPIKeys(organization, batch)...)
			}
		})
		if err != nil {
			return report, err
		}
		if err := canceled(ctx); err != nil {
			return report, err
		}
		if stop == stopOutOfTime {
			report.OutOfTime = true
			r.Logger.WarnContext(ctx, "idle api key revocation ran out of time; the rest waits for the next run")
			break
		}
		if stop == stopNotEnforced {
			switchedToDryRun = append(switchedToDryRun, organization.OrganizationID)
		}
	}

	// Reporting ends ReportBudget after it starts and no later than
	// ReportBudget past the time budget, so a late start cannot push it into
	// the activity timeout.
	reportCtx, cancelLatest := context.WithDeadline(ctx, deadline.Add(r.ReportBudget))
	defer cancelLatest()
	reportCtx, cancel := context.WithTimeout(reportCtx, r.ReportBudget)
	defer cancel()
	for _, organizationID := range switchedToDryRun {
		if reportCtx.Err() != nil {
			r.Logger.WarnContext(ctx, "idle api key revocation ran out of time to recount; reporting what it revoked")
			return report, canceled(ctx)
		}
		left, err := queries.CountIdleAPIKeysByOrganization(reportCtx, repo.CountIdleAPIKeysByOrganizationParams{
			IdleDays:               IdleAPIKeyWindowDays,
			InternalOrganizationID: r.InternalOrganization.ID(),
			OrganizationID:         pgtype.Text{String: organizationID, Valid: true},
			AsOf:                   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		})
		if err != nil {
			r.Logger.WarnContext(ctx, "count idle api keys left after switching to a dry run", attr.SlogOrganizationID(organizationID), attr.SlogError(err))
			continue
		}
		idleKeys := 0
		for _, organization := range left {
			idleKeys += int(organization.IdleKeys)
		}
		dryRun = append(dryRun, organizationID)
		r.countDryRun(ctx, &report, organizationID, idleKeys)
	}
	r.logDryRun(reportCtx, queries, dryRun)
	return report, canceled(ctx)
}

// canceled returns the activity's cancellation, if any, so an interrupted
// run is never reported as a finished one.
func canceled(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("idle api key revocation canceled: %w", err)
	}
	return nil
}

// shuffleForDay orders organizations by a hash of their ID and the day, so a
// run that runs out of time reaches different organizations first the next day.
func shuffleForDay(organizations []repo.CountIdleAPIKeysByOrganizationRow, now time.Time) {
	day := now.UTC().Format(time.DateOnly)
	rank := func(organizationID string) uint64 {
		h := fnv.New64a()
		_, _ = h.Write([]byte(day + "/" + organizationID))
		return h.Sum64()
	}
	slices.SortFunc(organizations, func(a, b repo.CountIdleAPIKeysByOrganizationRow) int {
		return cmp.Compare(rank(a.OrganizationID), rank(b.OrganizationID))
	})
}

// countDryRun adds an organization's idle keys to the dry-run count and logs
// one summary line for it.
func (r IdleAPIKeyRevocation) countDryRun(ctx context.Context, report *IdleAPIKeyRevocationReport, organizationID string, idleKeys int) {
	report.DryRun += idleKeys
	r.Logger.InfoContext(ctx, "idle api key revocation dry run: organization has idle keys",
		attr.SlogOrganizationID(organizationID),
		attr.SlogIdleAPIKeysDryRun(idleKeys),
	)
}

// organizationStop says why revokeOrganization stopped.
type organizationStop int

const (
	stopDone organizationStop = iota
	stopNotEnforced
	stopOutOfTime
)

// revokeOrganization revokes every idle key of an enforcing organization,
// oldest first, one page of PageSize keys per transaction, and passes the keys
// of each committed page to committed. Before each page it checks the kill
// switch again and then the deadline, and stops, revoking nothing more, when
// either fails.
func (r IdleAPIKeyRevocation) revokeOrganization(ctx context.Context, queries *repo.Queries, organization repo.CountIdleAPIKeysByOrganizationRow, deadline time.Time, committed func([]repo.ApiKey)) (organizationStop, error) {
	var after repo.ListIdleAPIKeysRow
	for {
		if !r.now().Before(deadline) {
			return stopOutOfTime, nil
		}
		page, err := queries.ListIdleAPIKeys(ctx, repo.ListIdleAPIKeysParams{
			OrganizationIds:        []string{organization.OrganizationID},
			IdleDays:               IdleAPIKeyWindowDays,
			InternalOrganizationID: r.InternalOrganization.ID(),
			AfterCreatedAt:         after.CreatedAt,
			AfterID:                uuid.NullUUID{UUID: after.ID, Valid: after.CreatedAt.Valid},
			MaxKeys:                r.PageSize,
			AsOf:                   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		})
		if ctx.Err() != nil {
			return stopOutOfTime, nil
		}
		if err != nil {
			return stopDone, fmt.Errorf("list idle api keys: %w", err)
		}
		if len(page) == 0 {
			return stopDone, nil
		}
		// The flag and the deadline are checked after the page is read, right
		// before its transaction: a dry-run switch or the deadline passing
		// during the read stops the page from being revoked.
		if !r.enforced(ctx, organization.OrganizationID, organization.OrganizationSlug.String) {
			r.Logger.WarnContext(ctx, "idle api key revocation no longer enforced; counting the rest as a dry run", attr.SlogOrganizationID(organization.OrganizationID))
			return stopNotEnforced, nil
		}
		if !r.now().Before(deadline) {
			return stopOutOfTime, nil
		}
		// A key the revoke query skips, because it was used meanwhile, stays
		// behind the cursor, so every page moves forward.
		after = page[len(page)-1]
		ids := make([]uuid.UUID, 0, len(page))
		for _, key := range page {
			ids = append(ids, key.ID)
		}
		batch, err := r.revoke(ctx, ids)
		if err != nil {
			return stopDone, err
		}
		committed(batch)
		if len(page) < int(r.PageSize) {
			return stopDone, nil
		}
	}
}

// logDryRun logs every idle key of dry-run organizations, oldest first, one
// page of PageSize keys at a time. It runs after every revocation, and a
// failure, or running out of reporting time, only costs the log lines.
func (r IdleAPIKeyRevocation) logDryRun(ctx context.Context, queries *repo.Queries, organizationIDs []string) {
	if len(organizationIDs) == 0 {
		return
	}
	var after repo.ListIdleAPIKeysRow
	for ctx.Err() == nil {
		page, err := queries.ListIdleAPIKeys(ctx, repo.ListIdleAPIKeysParams{
			OrganizationIds:        organizationIDs,
			IdleDays:               IdleAPIKeyWindowDays,
			InternalOrganizationID: r.InternalOrganization.ID(),
			AfterCreatedAt:         after.CreatedAt,
			AfterID:                uuid.NullUUID{UUID: after.ID, Valid: after.CreatedAt.Valid},
			MaxKeys:                r.PageSize,
			AsOf:                   pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false},
		})
		if err != nil {
			r.Logger.WarnContext(ctx, "list dry-run idle api keys", attr.SlogError(err))
			return
		}
		for _, key := range page {
			if ctx.Err() != nil {
				return
			}
			r.Logger.InfoContext(ctx, "idle api key revocation dry run: would revoke key", idleKeyAttrs(key)...)
		}
		if len(page) < int(r.PageSize) {
			return
		}
		after = page[len(page)-1]
	}
}

// enforced reports whether an organization's keys may be revoked. It decides
// from the flag provider's locally cached definitions only, confirmed within
// IdleAPIKeyFlagMaxAge: a remote lookup reports a transient failure, and a
// flag it omitted, the same way it reports a flag that does not exist. The
// presence of the switch and the age of the definitions come from one
// snapshot, so an emptied or unconfirmed snapshot never reads as "missing".
// Keys are revoked only when the dry-run kill switch is not defined, or is
// defined and evaluates to off for the organization. Anything else is a dry
// run: the switch on, stale definitions, a provider without local
// definitions, a failed lookup, and an evaluation the definitions cannot
// decide.
func (r IdleAPIKeyRevocation) enforced(ctx context.Context, organizationID, organizationSlug string) bool {
	definitions, ok := r.Flags.(feature.FlagDefinitions)
	if !ok {
		r.Logger.WarnContext(ctx, "flag provider has no local definitions to confirm the idle api key revocation kill switch; running as a dry run", attr.SlogOrganizationID(organizationID))
		return false
	}
	definition, err := definitions.HasFlagDefinition(ctx, feature.FlagIdleAPIKeyRevocationDryRun)
	if err != nil {
		r.Logger.WarnContext(ctx, "read idle api key revocation dry-run flag definition; running as a dry run", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
		return false
	}
	if time.Since(definition.ConfirmedAt) > IdleAPIKeyFlagMaxAge {
		r.Logger.WarnContext(ctx, "idle api key revocation flag definitions are stale; running as a dry run", attr.SlogOrganizationID(organizationID))
		return false
	}
	if !definition.Defined {
		return true
	}

	evaluation, err := feature.EvaluateFlagLocal(ctx, r.Flags, feature.FlagIdleAPIKeyRevocationDryRun, organizationID, feature.OrgProjectGroups(organizationSlug, ""), nil)
	if err != nil {
		r.Logger.WarnContext(ctx, "evaluate idle api key revocation dry-run flag; running as a dry run", attr.SlogError(err), attr.SlogOrganizationID(organizationID))
		return false
	}
	if evaluation == feature.EvaluationIndeterminate {
		r.Logger.WarnContext(ctx, "idle api key revocation dry-run flag is undecided for the organization; running as a dry run", attr.SlogOrganizationID(organizationID))
		return false
	}
	// The evaluation must come from the definitions confirmed above, still
	// within IdleAPIKeyFlagMaxAge when it finishes. If newer ones were
	// installed meanwhile, the off result may be theirs or the old ones', so
	// neither generation is known to have decided it.
	after, err := definitions.HasFlagDefinition(ctx, feature.FlagIdleAPIKeyRevocationDryRun)
	if err != nil || !after.Defined || after.Generation != definition.Generation || time.Since(after.ConfirmedAt) > IdleAPIKeyFlagMaxAge {
		r.Logger.WarnContext(ctx, "idle api key revocation flag definitions changed during evaluation; running as a dry run", attr.SlogOrganizationID(organizationID))
		return false
	}
	return evaluation == feature.EvaluationDisabled
}

// revoke soft-deletes the keys that are still idle in one transaction,
// removes each key's policy grants and audits each revocation the way a
// manual revoke does, with a system actor. It returns the keys it revoked.
func (r IdleAPIKeyRevocation) revoke(ctx context.Context, ids []uuid.UUID) ([]repo.ApiKey, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	ctx = contextvalues.SetActingSurface(ctx, string(audit.SurfaceSystem))

	tx, err := r.DB.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })

	revoked, err := repo.New(tx).RevokeIdleAPIKeys(ctx, repo.RevokeIdleAPIKeysParams{Ids: ids, IdleDays: IdleAPIKeyWindowDays, InternalOrganizationID: r.InternalOrganization.ID()})
	if err != nil {
		return nil, fmt.Errorf("revoke idle api keys: %w", err)
	}

	if err := finishSystemKeyRevocations(ctx, r.Logger, r.Audit, tx, revoked, urn.NewSystemPrincipal(idleAPIKeyRevokerComponent), &idleAPIKeyRevokerDisplayName); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit idle api key revocation: %w", err)
	}
	// The audit entries hold each key's details; these lines are for
	// operators, so they stop once the run is out of time and the count of
	// what was committed is still returned.
	for _, key := range revoked {
		if ctx.Err() != nil {
			break
		}
		r.Logger.InfoContext(ctx, "revoked idle api key",
			attr.SlogOrganizationID(key.OrganizationID),
			attr.SlogAPIKeyID(key.ID.String()),
			attr.SlogAPIKeyCreatedAt(key.CreatedAt.Time),
			attr.SlogAPIKeyLastAccessedAt(key.LastAccessedAt.Time),
		)
	}
	return revoked, nil
}

// finishSystemKeyRevocations completes keys a system job has just
// soft-deleted in tx: it removes each key's policy grants and audits each
// revocation the way a manual revoke does, with the given system actor.
func finishSystemKeyRevocations(ctx context.Context, logger *slog.Logger, auditLogger *audit.Logger, tx accessrepo.DBTX, revoked []repo.ApiKey, actor urn.Principal, actorDisplayName *string) error {
	access := accessrepo.New(tx)
	for _, key := range revoked {
		event, err := systemKeyRevokeEvent(ctx, logger, tx, key, actor, actorDisplayName)
		if err != nil {
			return err
		}
		if _, err := access.DeletePrincipalGrantsByPrincipal(ctx, accessrepo.DeletePrincipalGrantsByPrincipalParams{
			OrganizationID: key.OrganizationID,
			PrincipalUrn:   urn.NewAPIKeyPrincipal(key.ID),
		}); err != nil {
			return fmt.Errorf("remove api key %s policy: %w", key.ID, err)
		}
		if err := auditLogger.LogKeyRevoke(ctx, tx, event); err != nil {
			return fmt.Errorf("audit api key %s revocation: %w", key.ID, err)
		}
	}
	return nil
}

// systemKeyRevokeEvent describes one key a system job revoked, for the audit
// log. A legacy key's authority is its own policy grants. An agent key's
// authority is its delegated credential, recorded the way the owner's own
// agent key revocation records it; one too malformed to describe could never
// authenticate, so it is still revoked and audited without its credential.
func systemKeyRevokeEvent(ctx context.Context, logger *slog.Logger, tx accessrepo.DBTX, key repo.ApiKey, actor urn.Principal, actorDisplayName *string) (audit.LogKeyRevokeEvent, error) {
	event := audit.LogKeyRevokeEvent{
		OrganizationID:   key.OrganizationID,
		ProjectID:        key.ProjectID,
		Actor:            actor,
		ActorDisplayName: actorDisplayName,
		ActorSlug:        nil,
		KeyURN:           urn.NewAPIKey(key.ID),
		KeyName:          key.Name,
		Scopes:           key.Scopes,
		AgentCredential:  nil,
		PolicyGrants:     nil,
	}
	if key.SubjectUrn.Valid {
		event.Scopes = []string{}
		credential, err := agentKeyAuditMetadata(key)
		if err != nil {
			logger.WarnContext(ctx, "revoking agent api key without its credential in the audit entry",
				attr.SlogError(err), attr.SlogOrganizationID(key.OrganizationID), attr.SlogAPIKeyID(key.ID.String()))
			return event, nil
		}
		event.AgentCredential = credential
		return event, nil
	}

	grants, err := authz.LoadGrants(ctx, tx, key.OrganizationID, []urn.Principal{urn.NewAPIKeyPrincipal(key.ID)})
	if err != nil {
		return event, fmt.Errorf("load api key %s policy: %w", key.ID, err)
	}
	event.PolicyGrants, err = PolicyAuditPayload(grantsToRoleGrants(grants))
	if err != nil {
		return event, fmt.Errorf("prepare api key %s audit: %w", key.ID, err)
	}
	return event, nil
}

func idleKeyAttrs(key repo.ListIdleAPIKeysRow) []any {
	attrs := []any{
		attr.SlogOrganizationID(key.OrganizationID),
		attr.SlogAPIKeyID(key.ID.String()),
		attr.SlogAPIKeyCreatedAt(key.CreatedAt.Time),
		attr.SlogAPIKeyLastAccessedAt(key.LastAccessedAt.Time),
	}
	if key.ProjectID.Valid {
		attrs = append(attrs, attr.SlogProjectID(key.ProjectID.UUID.String()))
	}
	return attrs
}

// revokedIdleAPIKeys describes keys revoked from one organization for the
// report.
func revokedIdleAPIKeys(organization repo.CountIdleAPIKeysByOrganizationRow, revoked []repo.ApiKey) []RevokedIdleAPIKey {
	described := make([]RevokedIdleAPIKey, 0, len(revoked))
	for _, key := range revoked {
		described = append(described, RevokedIdleAPIKey{
			OrganizationID:   key.OrganizationID,
			OrganizationSlug: organization.OrganizationSlug.String,
			OrganizationName: organization.OrganizationName.String,
			ID:               key.ID,
			Name:             key.Name,
			KeyPrefix:        key.KeyPrefix,
			ProjectID:        key.ProjectID,
			CreatedAt:        key.CreatedAt.Time,
			LastUsedAt:       timePtr(key.LastAccessedAt),
			ExpiresAt:        timePtr(key.ExpiresAt),
		})
	}
	return described
}
