package productfeatures

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	"github.com/speakeasy-api/gram/server/internal/productfeatures/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

type MutationActor struct {
	Principal   urn.Principal
	DisplayName *string
	Slug        *string
}

type Mutator struct {
	client *Client
	audit  *audit.Logger
}

func NewMutator(client *Client, auditLogger *audit.Logger) *Mutator {
	return &Mutator{client: client, audit: auditLogger}
}

const mutationCacheTimeout = 5 * time.Second

func mutationCacheContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), mutationCacheTimeout)
}

func rollbackTransaction(ctx context.Context, rollback func(context.Context) error) error {
	return rollback(context.WithoutCancel(ctx))
}

// MutationLockFeatures lists the feature cache locks a change to feature must
// hold.
func MutationLockFeatures(feature Feature) []Feature {
	return []Feature{feature}
}

// LockFeatureChange acquires the locks for a change to feature. The caller must
// begin its transaction on the returned connection, call ApplyFeatureChangeTx,
// commit, call StoreCommittedFeatureChange, and only then release.
func (m *Mutator) LockFeatureChange(ctx context.Context, organizationID string, feature Feature) (*pgxpool.Conn, func(), error) {
	conn, release, err := m.client.acquireFeatureCacheLocks(ctx, organizationID, MutationLockFeatures(feature))
	if err != nil {
		return nil, nil, fmt.Errorf("lock feature cache state: %w", err)
	}
	return conn, release, nil
}

// ApplyFeatureChangeTx makes one feature change and its audit record inside
// dbtx. It reports whether durable state changed. The caller must hold the locks
// from LockFeatureChange on the connection that owns dbtx.
func (m *Mutator) ApplyFeatureChangeTx(ctx context.Context, dbtx pgx.Tx, organizationID string, feature Feature, enabled bool, actor MutationActor) (bool, error) {
	return m.applyFeatureTx(ctx, dbtx, organizationID, feature, enabled, actor)
}

// StoreCommittedFeatureChange refreshes the cache after a committed change.
// Call it while the locks from LockFeatureChange are still held.
func (m *Mutator) StoreCommittedFeatureChange(ctx context.Context, organizationID string, feature Feature, enabled bool) {
	cacheCtx, cancel := mutationCacheContext(ctx)
	defer cancel()
	if feature == FeatureSkills && !enabled {
		return
	}
	_ = m.client.storeFeatureCache(cacheCtx, organizationID, feature, enabled, "failed to cache feature flag state")
}

func (m *Mutator) SetFeature(ctx context.Context, organizationID string, feature Feature, enabled bool, actor MutationActor) error {
	// Skills is always on, so disabling it remains a silent no-op.
	if feature == FeatureSkills && !enabled {
		return nil
	}

	lockConn, releaseFeatureLock, err := m.client.acquireFeatureCacheLocks(ctx, organizationID, []Feature{feature})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock feature cache state").LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
	}
	defer releaseFeatureLock()

	dbtx, err := lockConn.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin feature flag transaction").LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
	}
	defer o11y.NoLogDefer(func() error { return rollbackTransaction(ctx, dbtx.Rollback) })

	if _, err := m.applyFeatureTx(ctx, dbtx, organizationID, feature, enabled, actor); err != nil {
		return err
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit feature flag change").LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
	}

	m.StoreCommittedFeatureChange(ctx, organizationID, feature, enabled)
	return nil
}

func (m *Mutator) applyFeatureTx(ctx context.Context, dbtx pgx.Tx, organizationID string, feature Feature, enabled bool, actor MutationActor) (bool, error) {
	if isRetiredFeature(feature) {
		return false, oops.E(oops.CodeInvalid, nil, "unknown product feature")
	}
	if feature == FeatureSkills && !enabled {
		return false, nil
	}

	syncGateway := func() error { return nil }
	if feature == FeatureOrganizationGatewayDisabled {
		var err error
		syncGateway, err = prepareGatewayAuthClients(ctx, dbtx, organizationID)
		if err != nil {
			return false, err
		}
	}

	// Derive changed from the write itself so audit records exactly the
	// transition that commits, without a read-then-write race.
	q := repo.New(dbtx)
	changed := false
	if enabled && feature == FeatureSkills {
		inserted, err := EnableSkillsTx(ctx, dbtx, organizationID)
		if err != nil {
			return false, oops.E(oops.CodeUnexpected, err, "enable Skills feature").LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
		}
		changed = inserted
	} else if enabled {
		// A feature that reads as on with no row is already on for an
		// organization that never chose. Turning it on still records the
		// choice as a row, but nothing changed, so no toggle is audited.
		alreadyOn := false
		if feature.onWhenUnconfigured() {
			current, err := q.IsFeatureEnabled(ctx, repo.IsFeatureEnabledParams{OrganizationID: organizationID, FeatureName: string(feature)})
			if err != nil {
				return false, fmt.Errorf("read %s choice: %w", feature, err)
			}
			alreadyOn = current
		}
		inserted, err := q.EnableFeature(ctx, repo.EnableFeatureParams{OrganizationID: organizationID, FeatureName: string(feature)})
		if err != nil {
			return false, oops.E(oops.CodeUnexpected, err, "enable organization feature flag %q", feature).LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
		}
		changed = inserted > 0 && !alreadyOn
	} else {
		// These features read as on until an administrator turns them off
		// (for example, the gateway is off until an administrator opts in).
		// Persist the first choice as a soft-deleted flag, retaining the
		// existing API.
		if feature.onWhenUnconfigured() {
			current, err := q.IsFeatureEnabled(ctx, repo.IsFeatureEnabledParams{OrganizationID: organizationID, FeatureName: string(feature)})
			if err != nil {
				return false, fmt.Errorf("read %s choice: %w", feature, err)
			}
			if !current {
				return false, nil
			}
			if _, err := q.EnableFeature(ctx, repo.EnableFeatureParams{OrganizationID: organizationID, FeatureName: string(feature)}); err != nil {
				return false, fmt.Errorf("record %s choice: %w", feature, err)
			}
		}
		_, err := q.DeleteFeature(ctx, repo.DeleteFeatureParams{OrganizationID: organizationID, FeatureName: string(feature)})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return false, oops.E(oops.CodeUnexpected, err, "disable organization feature flag %q", feature).LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
		default:
			changed = true
		}
	}

	if err := syncGateway(); err != nil {
		return false, err
	}

	if changed {
		if err := m.logFeatureToggled(ctx, dbtx, organizationID, feature, enabled, actor); err != nil {
			return false, err
		}
	}
	return changed, nil
}

func (m *Mutator) logFeatureToggled(ctx context.Context, dbtx pgx.Tx, organizationID string, feature Feature, enabled bool, actor MutationActor) error {
	org, err := orgrepo.New(dbtx).GetOrganizationMetadata(ctx, organizationID)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "read organization for feature toggle audit event").LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
	}
	if err := m.audit.LogOrganizationProductFeatureToggled(ctx, dbtx, audit.LogOrganizationProductFeatureToggledEvent{
		OrganizationID: organizationID, Actor: actor.Principal, ActorDisplayName: actor.DisplayName, ActorSlug: actor.Slug,
		OrganizationName: org.Name, OrganizationSlug: org.Slug, FeatureName: string(feature), FeatureEnabled: enabled,
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "record feature toggle audit event").LogError(ctx, m.client.logger, attr.SlogOrganizationID(organizationID))
	}
	return nil
}
