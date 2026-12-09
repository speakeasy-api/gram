package admin

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

type groupIdentifyCall struct {
	groupType  string
	groupKey   string
	properties map[string]any
}

// recordingGroupIdentifier stands in for the PostHog client, which is the one
// dependency here that cannot run in a test.
type recordingGroupIdentifier struct {
	mu    sync.Mutex
	calls []groupIdentifyCall
	err   error
}

func (r *recordingGroupIdentifier) GroupIdentify(_ context.Context, groupType string, groupKey string, groupProperties map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, groupIdentifyCall{groupType: groupType, groupKey: groupKey, properties: groupProperties})
	return r.err
}

func (r *recordingGroupIdentifier) recorded() []groupIdentifyCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]groupIdentifyCall(nil), r.calls...)
}

func TestUpdateOrganization_InternalMirrorsToPostHog(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	identifier := &recordingGroupIdentifier{}
	svc.SetOrganizationGroupIdentifier(identifier)
	seedOrg(t, ctx, conn, orgFixture{id: "org_mirror", name: "Mirror Co", slug: "mirror-co"})

	for _, internal := range []bool{true, false} {
		_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_mirror", Internal: new(internal)})
		require.NoError(t, err)
	}

	require.Equal(t, []groupIdentifyCall{
		{groupType: "organization", groupKey: "mirror-co", properties: map[string]any{"is_internal": true}},
		{groupType: "organization", groupKey: "mirror-co", properties: map[string]any{"is_internal": false}},
	}, identifier.recorded(), "the group is keyed by slug and un-marking must send false explicitly")
}

func TestUpdateOrganization_InternalResendsUnchangedValue(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	identifier := &recordingGroupIdentifier{}
	svc.SetOrganizationGroupIdentifier(identifier)
	seedOrg(t, ctx, conn, orgFixture{id: "org_resend", name: "Resend Co", slug: "resend-co"})

	for range 2 {
		_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_resend", Internal: new(true)})
		require.NoError(t, err)
	}

	calls := identifier.recorded()
	require.Len(t, calls, 2, "saving again must re-send so drift can be repaired")
	require.Equal(t, map[string]any{"is_internal": true}, calls[1].properties)
}

func TestUpdateOrganization_InternalSurvivesPostHogFailure(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	identifier := &recordingGroupIdentifier{err: errors.New("posthog unreachable")}
	svc.SetOrganizationGroupIdentifier(identifier)
	seedOrg(t, ctx, conn, orgFixture{id: "org_ph_down", name: "Down Co", slug: "down-co"})

	res, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_ph_down", Internal: new(true)})
	require.NoError(t, err)
	require.True(t, res.Internal)
	// The failing call has to have been made, or this proves nothing about
	// how a failure is handled.
	require.Len(t, identifier.recorded(), 1)
}

func TestUpdateOrganization_InternalWithoutPostHog(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	svc.SetOrganizationGroupIdentifier(nil)
	seedOrg(t, ctx, conn, orgFixture{id: "org_no_ph", name: "Offline Co", slug: "offline-co"})

	res, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_no_ph", Internal: new(true)})
	require.NoError(t, err)
	require.True(t, res.Internal)
}

func TestUpdateOrganization_InternalUnknownOrganizationSendsNothing(t *testing.T) {
	t.Parallel()

	ctx, svc, _ := newTestAdminService(t)
	identifier := &recordingGroupIdentifier{}
	svc.SetOrganizationGroupIdentifier(identifier)

	_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_missing", Internal: new(true)})
	requireOopsCode(t, err, oops.CodeNotFound)
	require.Empty(t, identifier.recorded())
}

// lockProbeIdentifier stands in for PostHog and, while it is being called,
// tries to take the organization's row lock from another connection.
type lockProbeIdentifier struct {
	conn           *pgxpool.Pool
	organizationID string

	mu         sync.Mutex
	properties []map[string]any
	lockErrs   []error
}

func (p *lockProbeIdentifier) GroupIdentify(ctx context.Context, _ string, _ string, groupProperties map[string]any) error {
	err := p.tryLock(ctx)

	p.mu.Lock()
	defer p.mu.Unlock()
	p.properties = append(p.properties, groupProperties)
	p.lockErrs = append(p.lockErrs, err)
	return nil
}

// tryLock asks for the row lock on a second connection and gives up shortly
// after: a held lock makes the wait run out, a free one is granted at once.
// It runs outside a transaction, so a granted lock is released straight away.
func (p *lockProbeIdentifier) tryLock(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	if _, err := repo.New(p.conn).LockOrganizationInternal(ctx, p.organizationID); err != nil {
		return fmt.Errorf("lock organization: %w", err)
	}
	return nil
}

func TestUpdateOrganization_InternalMirrorsUnderTheRowLock(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_mirror_lock", name: "Ordered Co", slug: "ordered-co"})
	probe := &lockProbeIdentifier{conn: conn, organizationID: "org_mirror_lock", mu: sync.Mutex{}, properties: nil, lockErrs: nil}
	svc.SetOrganizationGroupIdentifier(probe)

	_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_mirror_lock", Internal: new(true)})
	require.NoError(t, err)

	// Holding the lock while the value is handed to PostHog is what keeps two
	// overlapping changes from being sent in the opposite order to the one
	// they were stored in.
	require.Len(t, probe.lockErrs, 1)
	require.ErrorIs(t, probe.lockErrs[0], context.DeadlineExceeded, "the organization row must stay locked while its label is sent")
}

func TestMirrorOrganizationInternal_SendsTheStoredLabel(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	identifier := &recordingGroupIdentifier{}
	svc.SetOrganizationGroupIdentifier(identifier)
	seedOrg(t, ctx, conn, orgFixture{id: "org_mirror_stored", name: "Stored Co", slug: "stored-co"})

	_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_mirror_stored", Internal: new(true)})
	require.NoError(t, err)

	// A second change lands before the first request gets to its mirror step.
	_, err = repo.New(conn).AdminSetOrganizationInternal(ctx, repo.AdminSetOrganizationInternalParams{ID: "org_mirror_stored", Internal: false})
	require.NoError(t, err)
	svc.mirrorOrganizationInternal(ctx, "org_mirror_stored")

	calls := identifier.recorded()
	require.Len(t, calls, 2)
	require.Equal(t, map[string]any{"is_internal": false}, calls[1].properties, "a late mirror must send what is stored now, not what its request asked for")
}

// reentrantIdentifier stands in for PostHog and, on its first call, runs the
// mirror again for the same organization. The outer mirror still holds the row
// lock at that point, so the inner one meets a lock it cannot get.
type reentrantIdentifier struct {
	svc            *Service
	organizationID string

	mu        sync.Mutex
	calls     int
	innerTook time.Duration
}

func (r *reentrantIdentifier) GroupIdentify(ctx context.Context, _ string, _ string, _ map[string]any) error {
	r.mu.Lock()
	r.calls++
	first := r.calls == 1
	r.mu.Unlock()
	if !first {
		return nil
	}

	started := time.Now()
	r.svc.mirrorOrganizationInternal(ctx, r.organizationID)

	r.mu.Lock()
	defer r.mu.Unlock()
	r.innerTook = time.Since(started)
	return nil
}

func TestMirrorOrganizationInternal_GivesUpOnAHeldRowLock(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	seedOrg(t, ctx, conn, orgFixture{id: "org_mirror_wait", name: "Waiting Co", slug: "waiting-co"})
	identifier := &reentrantIdentifier{svc: svc, organizationID: "org_mirror_wait", mu: sync.Mutex{}, calls: 0, innerTook: 0}
	svc.SetOrganizationGroupIdentifier(identifier)

	res, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_mirror_wait", Internal: new(true)})
	require.NoError(t, err, "the change is saved, so a mirror that cannot get the lock must not fail it")
	require.True(t, res.Internal)

	// The blocked mirror sent nothing and stopped waiting on its own deadline.
	require.Equal(t, 1, identifier.calls)
	require.GreaterOrEqual(t, identifier.innerTook, organizationInternalMirrorWait)
	require.Less(t, identifier.innerTook, 4*organizationInternalMirrorWait)
}

func TestUpdateOrganization_InternalMirrorsAfterTheRequestIsCancelled(t *testing.T) {
	t.Parallel()

	ctx, svc, conn := newTestAdminService(t)
	identifier := &recordingGroupIdentifier{}
	svc.SetOrganizationGroupIdentifier(identifier)
	seedOrg(t, ctx, conn, orgFixture{id: "org_mirror_cancelled", name: "Cancelled Co", slug: "cancelled-co"})
	_, err := svc.UpdateOrganization(ctx, &gen.UpdateOrganizationPayload{ID: "org_mirror_cancelled", Internal: new(true)})
	require.NoError(t, err)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	svc.mirrorOrganizationInternal(cancelled, "org_mirror_cancelled")

	calls := identifier.recorded()
	require.Len(t, calls, 2, "a saved change is mirrored even when its request has gone away")
	require.Equal(t, map[string]any{"is_internal": true}, calls[1].properties)
}
