// Listing-witnessed live enforcement for proxied backends. tools/call
// requests carry no annotation hints, so live annotation grants against
// remote/tunneled servers are authorized by WITNESS: the tools/list rows
// relayed under a consent grant (post-RBAC, post-consent filtering),
// recorded before relay and consulted at call time. Anything unwitnessed
// falls back to the frozen name grant — fail narrow.
//
// The record is keyed by the consent grant alone. The client-sent
// Mcp-Session-Id is deliberately not part of the key: it is client input,
// and with a long TTL a client could otherwise mint unbounded keys against a
// stateless upstream. Every connection on one grant shares one record, and
// any listing on the grant replaces it.
//
// Freshness contract, deliberately weaker than "the most recent listing":
// the record lives for sessionToolWitnessTTL after it was written, and every
// call it authorizes slides that window forward, so a grant that keeps
// calling without re-listing keeps its record indefinitely. A tool witnessed
// carrying a matching hint therefore stays callable until the next listing
// on the grant drops or relabels it, or until the grant goes a full TTL
// without listing or an authorized call. Cursor-mismatched pages drop the
// record rather than merging, and a fresh first page replaces it wholesale,
// but there is no cross-page atomicity. Live grants inherently trust the
// upstream's declared hints (the labels are author-provided and the freeze
// toggle is the pinning mechanism); within that boundary the accepted
// residual is a tool the upstream itself listed with matching hints, which
// the upstream has since dropped or relabeled while the grant kept calling
// without listing again.

package toolfilter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	redisCache "github.com/go-redis/cache/v9"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/cache"
)

const (
	// sessionToolWitnessTTL is how long a grant's record survives without a
	// listing or an authorized call; each of those restarts it. Long-lived
	// clients list once per connection and then call for hours, so the window
	// must outlast a working day of calls between listings. One record per
	// grant keeps the total small (about 1.5 KB for a typical record).
	sessionToolWitnessTTL = 24 * time.Hour

	// sessionToolWitnessMaxNameBytes mirrors the consent snapshot per-name cap.
	sessionToolWitnessMaxNameBytes = 200

	// sessionToolWitnessMaxCursorBytes bounds the upstream-controlled cursor
	// stored on the witness so a hostile upstream cannot inflate Redis
	// documents through pagination cursors.
	sessionToolWitnessMaxCursorBytes = 2048
)

// WitnessedTool is one listing row relayed under the grant, with the
// vocabulary values whose hints the upstream declared explicitly true.
type WitnessedTool struct {
	Name        string   `json:"name"`
	Annotations []string `json:"annotations"`
}

// sessionToolWitness is the listing witness for one consent grant: rows
// accumulate in cursor order from a first page onward and the record is
// replaced wholesale by the next first page.
type sessionToolWitness struct {
	// GrantID is the consent grant identity, stable across refresh-token
	// rotations.
	GrantID string `json:"grant_id"`

	// Tools are the live-matched rows relayed since the last first page.
	Tools []WitnessedTool `json:"tools"`

	// ExpectedCursor is the cursor the next witnessed page must carry;
	// empty means only a first page may extend the record. A mismatched
	// page drops the record rather than merging generations.
	ExpectedCursor string `json:"expected_cursor"`

	Complete bool `json:"complete"`
}

// WitnessMatch is the outcome of a call-time witness lookup.
type WitnessMatch string

const (
	// WitnessMatched means the record holds the tool with a matching hint.
	WitnessMatched WitnessMatch = "matched"

	// WitnessNotEligible means the lookup had no grant, tool name, or live
	// annotation to match against.
	WitnessNotEligible WitnessMatch = "not_eligible"

	// WitnessRecordMissing means the grant has no record: it never listed,
	// the record expired, or a malformed page dropped it. The store cannot
	// tell these apart.
	WitnessRecordMissing WitnessMatch = "record_missing"

	// WitnessToolNotListed means the record exists but holds no row for the
	// tool.
	WitnessToolNotListed WitnessMatch = "tool_not_listed"

	// WitnessHintNotMatched means the record holds the tool, but none of its
	// declared hints is a live annotation of the grant.
	WitnessHintNotMatched WitnessMatch = "hint_not_matched"

	// WitnessStoreFailed means the record could not be read.
	WitnessStoreFailed WitnessMatch = "store_failed"
)

func sessionToolWitnessCacheKey(grantID string) string {
	return fmt.Sprintf("sessionToolWitness:%s", grantID)
}

// CacheKey implements cache.CacheableObject.
func (w sessionToolWitness) CacheKey() string {
	return sessionToolWitnessCacheKey(w.GrantID)
}

// AdditionalCacheKeys implements cache.CacheableObject.
func (w sessionToolWitness) AdditionalCacheKeys() []string { return nil }

// TTL implements cache.CacheableObject.
func (w sessionToolWitness) TTL() time.Duration { return sessionToolWitnessTTL }

// SessionToolWitnessStore records the listing rows relayed to each session
// and answers call-time live-annotation matches against them. Every failure
// path narrows: a store outage or malformed page can only reduce what a
// call may reach, never extend it.
type SessionToolWitnessStore struct {
	logger *slog.Logger
	cache  cache.TypedCacheObject[sessionToolWitness]
}

func NewSessionToolWitnessStore(logger *slog.Logger, adapter cache.Cache) *SessionToolWitnessStore {
	return &SessionToolWitnessStore{
		logger: logger,
		cache:  cache.NewTypedObjectCache[sessionToolWitness](logger, adapter, cache.SuffixNone),
	}
}

// WitnessPage records one relayed tools/list page for the grant.
// requestCursor is the cursor the client requested (empty for a first
// page, which replaces the record wholesale); nextCursor is the upstream's
// continuation (empty completes the listing). Callers commit the filtered
// result first and witness after, so a page that failed filtering never
// leaves authorization behind. Errors are logged, never surfaced — a
// witness failure narrows live matching, it must not fail the relay.
func (s *SessionToolWitnessStore) WitnessPage(ctx context.Context, grantID, requestCursor string, tools []WitnessedTool, nextCursor string) {
	if grantID == "" {
		return
	}

	var witness sessionToolWitness
	if requestCursor == "" {
		witness = sessionToolWitness{
			GrantID:        grantID,
			Tools:          nil,
			ExpectedCursor: "",
			Complete:       false,
		}
	} else {
		cached, err := s.cache.Get(ctx, sessionToolWitnessCacheKey(grantID))
		if err != nil || cached.ExpectedCursor != requestCursor || cached.Complete {
			s.drop(ctx, grantID)
			return
		}
		witness = cached
	}

	seen := make(map[string]bool, len(witness.Tools)+len(tools))
	for _, tool := range witness.Tools {
		seen[tool.Name] = true
	}
	for _, tool := range tools {
		if tool.Name == "" || len(tool.Name) > sessionToolWitnessMaxNameBytes || seen[tool.Name] {
			s.drop(ctx, grantID)
			return
		}
		seen[tool.Name] = true
		witness.Tools = append(witness.Tools, tool)
	}
	if len(witness.Tools) > MaxTools {
		s.drop(ctx, grantID)
		return
	}

	if len(nextCursor) > sessionToolWitnessMaxCursorBytes {
		s.drop(ctx, grantID)
		return
	}
	witness.ExpectedCursor = nextCursor
	witness.Complete = nextCursor == ""

	if err := s.cache.Store(ctx, witness); err != nil {
		s.logger.WarnContext(ctx, "store session tool witness", attr.SlogError(err))
	}
}

func (s *SessionToolWitnessStore) drop(ctx context.Context, grantID string) {
	if err := s.cache.DeleteByKey(ctx, sessionToolWitnessCacheKey(grantID)); err != nil {
		s.logger.DebugContext(ctx, "drop session tool witness", attr.SlogError(err))
	}
}

// MatchesWitnessed reports whether the grant's record holds a listing row
// for the named tool carrying a hint matching any of the given annotation
// values. Anything but [WitnessMatched] is a refusal, and the outcome names
// why. A match slides the record's TTL forward so a grant that keeps calling
// keeps its record; a failed refresh is logged and does not revoke the
// match it was refreshing.
func (s *SessionToolWitnessStore) MatchesWitnessed(ctx context.Context, grantID, name string, values []string) WitnessMatch {
	if grantID == "" || name == "" || len(values) == 0 {
		return WitnessNotEligible
	}
	key := sessionToolWitnessCacheKey(grantID)

	witness, err := s.cache.Get(ctx, key)
	switch {
	case errors.Is(err, redisCache.ErrCacheMiss):
		return WitnessRecordMissing
	case err != nil:
		s.logger.WarnContext(ctx, "read session tool witness", attr.SlogError(err))
		return WitnessStoreFailed
	}

	outcome := WitnessToolNotListed
	for _, tool := range witness.Tools {
		if tool.Name != name {
			continue
		}
		outcome = WitnessHintNotMatched
		if slices.ContainsFunc(tool.Annotations, func(value string) bool { return slices.Contains(values, value) }) {
			outcome = WitnessMatched
			break
		}
	}
	if outcome != WitnessMatched {
		return outcome
	}

	if err := s.cache.Expire(ctx, key, sessionToolWitnessTTL); err != nil {
		s.logger.WarnContext(ctx, "refresh session tool witness ttl", attr.SlogError(err))
	}
	return WitnessMatched
}
