package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/speakeasy-api/gram/server/internal/plugins/repo"
)

const legacyHooksPassiveRetry = time.Minute
const legacyHooksPassiveLimit = 256

var errLegacyHooksPassivePending = errors.New("legacy hooks verification is already in progress")

type legacyHooksPassiveEntry struct {
	ref     flatCredentialReference
	err     error
	retryAt time.Time // Zero while a verification is in flight.
}

// Only passive reads use this process-local, bounded proof cache. Strict
// publication/download/recovery paths always verify independently. In-flight
// readers fail closed without waiting: independent settings/status remain usable
// even while GitHub is slow, and nested reads cannot deadlock the verifier.
type legacyHooksPassive struct {
	mu      sync.Mutex
	entries map[[32]byte]legacyHooksPassiveEntry
}

func newLegacyHooksPassive() legacyHooksPassive {
	return legacyHooksPassive{mu: sync.Mutex{}, entries: nil}
}

func (p *legacyHooksPassive) begin(key [32]byte, now time.Time) (bool, flatCredentialReference, error) {
	var empty flatCredentialReference
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, entry := range p.entries {
		if !entry.retryAt.IsZero() && !now.Before(entry.retryAt) {
			delete(p.entries, k)
		}
	}
	if entry, ok := p.entries[key]; ok {
		return false, entry.ref, entry.err
	}
	if len(p.entries) >= legacyHooksPassiveLimit {
		// Do not evict active work or turn a burst of distinct bindings into an
		// unbounded cache. A subsequent passive poll can try again.
		return false, empty, errLegacyHooksPassivePending
	}
	if p.entries == nil {
		p.entries = make(map[[32]byte]legacyHooksPassiveEntry)
	}
	p.entries[key] = legacyHooksPassiveEntry{ref: empty, err: errLegacyHooksPassivePending, retryAt: time.Time{}}
	return true, empty, nil
}

func (p *legacyHooksPassive) finish(key [32]byte, err error, now time.Time, ref flatCredentialReference) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if (err == nil && ref.keyHash == "") || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		delete(p.entries, key)
		return
	}
	p.entries[key] = legacyHooksPassiveEntry{ref: ref, err: err, retryAt: now.Add(legacyHooksPassiveRetry)}
}

func legacyHooksPassiveKey(projectID uuid.UUID, orgID string, installationID int64, connection repo.PluginGithubConnection, binding repo.PluginRepositoryBinding, settings repo.ProjectMarketplaceSetting) ([32]byte, error) {
	// Hash complete snapshots, including nullable choice, immutable binding ID,
	// repository/installation identity and publication metadata. No credentials
	// or stale connection results are retained in the cache.
	data, err := json.Marshal([]any{projectID, orgID, installationID, connection, binding, settings})
	return sha256.Sum256(data), err
}

func (s *Service) reconcileLegacyHooksPassive(ctx context.Context, projectID uuid.UUID, orgID string, connection repo.PluginGithubConnection) (repo.PluginGithubConnection, error) {
	binding, err := s.repo.GetPluginRepositoryBinding(ctx, projectID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return connection, fmt.Errorf("read passive legacy hooks binding: %w", err)
	}
	settings, err := s.repo.GetMarketplaceSettings(ctx, projectID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return connection, fmt.Errorf("read passive legacy hooks choice: %w", err)
	}
	var installationID int64
	if s.github != nil {
		installationID = s.github.InstallationID
	}
	key, err := legacyHooksPassiveKey(projectID, orgID, installationID, connection, binding, settings)
	if err != nil {
		return connection, err
	}
	start, ref, err := s.legacyHooksPassive.begin(key, time.Now())
	if !start {
		if err == nil {
			err = s.checkFlatCredential(ctx, projectID, orgID, ref)
		}
		return connection, err
	}
	reconciled, err := s.reconcileLegacyHooks(ctx, projectID, orgID, connection, legacyHooksCheck{rename: false, orgSlug: "", flatProof: &ref})
	if err != nil || connection.PublishedHooksVersion != reconciled.PublishedHooksVersion ||
		!equalHooksSnapshot(connection.PublishedHooksConfig, reconciled.PublishedHooksConfig) {
		var empty flatCredentialReference
		ref = empty
	}
	s.legacyHooksPassive.finish(key, err, time.Now(), ref)
	return reconciled, err
}
