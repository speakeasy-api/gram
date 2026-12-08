package toolfilter

import (
	"fmt"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func witnessStoreForTest(t *testing.T) *SessionToolWitnessStore {
	t.Helper()
	return NewSessionToolWitnessStore(testenv.NewLogger(t), testenv.NewMemoryCache())
}

// redisWitnessStoreForTest backs the store with miniredis so tests can
// advance the clock and observe real TTL expiry and refresh.
func redisWitnessStoreForTest(t *testing.T) (*SessionToolWitnessStore, *miniredis.Miniredis) {
	t.Helper()
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	return NewSessionToolWitnessStore(testenv.NewLogger(t), cache.NewRedisCacheAdapter(client)), mr
}

func readOnlyTool(name string) WitnessedTool {
	return WitnessedTool{Name: name, Annotations: []string{AnnotationReadOnly}}
}

var readOnly = []string{AnnotationReadOnly}

func TestSessionToolWitness_SinglePageAuthorizes(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "grant-1", "", []WitnessedTool{readOnlyTool("get_a")}, "")

	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "grant-1", "get_a", readOnly))
	require.Equal(t, WitnessHintNotMatched, s.MatchesWitnessed(t.Context(), "grant-1", "get_a", []string{AnnotationDestructive}))
	require.Equal(t, WitnessToolNotListed, s.MatchesWitnessed(t.Context(), "grant-1", "get_b", readOnly))
	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "other-grant", "get_a", readOnly), "witness is per grant")
}

func TestSessionToolWitness_IneligibleLookupsNeverMatch(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "", "", []WitnessedTool{readOnlyTool("a")}, "")
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("a")}, "")

	require.Equal(t, WitnessNotEligible, s.MatchesWitnessed(t.Context(), "", "a", readOnly))
	require.Equal(t, WitnessNotEligible, s.MatchesWitnessed(t.Context(), "g", "", readOnly))
	require.Equal(t, WitnessNotEligible, s.MatchesWitnessed(t.Context(), "g", "a", nil))
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "a", readOnly))
}

func TestSessionToolWitness_MidPaginationRowsAuthorize(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("page1_tool")}, "cursor-2")

	// The client saw page 1; its tools are callable before pagination ends.
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "page1_tool", readOnly))

	s.WitnessPage(t.Context(), "g", "cursor-2", []WitnessedTool{readOnlyTool("page2_tool")}, "")
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "page1_tool", readOnly))
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "page2_tool", readOnly))
}

func TestSessionToolWitness_FreshFirstPageReplacesWholesale(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("old_tool")}, "")
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "old_tool", readOnly))

	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("new_tool")}, "")
	require.Equal(t, WitnessToolNotListed, s.MatchesWitnessed(t.Context(), "g", "old_tool", readOnly), "a re-list retires the prior witness")
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "new_tool", readOnly))
}

func TestSessionToolWitness_RelistThatRelabelsToolRefusesIt(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("tool")}, "")
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "tool", readOnly))

	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{{Name: "tool", Annotations: []string{AnnotationDestructive}}}, "")
	require.Equal(t, WitnessHintNotMatched, s.MatchesWitnessed(t.Context(), "g", "tool", readOnly))
}

func TestSessionToolWitness_OutOfOrderCursorDropsWitness(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("a")}, "cursor-2")
	s.WitnessPage(t.Context(), "g", "stale-cursor", []WitnessedTool{readOnlyTool("b")}, "")

	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "g", "a", readOnly), "mismatch drops the whole witness")
	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "g", "b", readOnly))
}

func TestSessionToolWitness_ContinuationWithoutFirstPageIsIgnored(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "cursor-2", []WitnessedTool{readOnlyTool("orphan")}, "")
	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "g", "orphan", readOnly))
}

func TestSessionToolWitness_DuplicateAndOversizeRowsDropWitness(t *testing.T) {
	t.Parallel()

	s := witnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("a"), readOnlyTool("a")}, "")
	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "g", "a", readOnly))

	s.WitnessPage(t.Context(), "g2", "", []WitnessedTool{{Name: "", Annotations: nil}}, "")
	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "g2", "x", readOnly))
}

func TestWitnessMatchesFullInventoryBudget(t *testing.T) {
	t.Parallel()

	store := witnessStoreForTest(t)
	tools := make([]WitnessedTool, MaxTools)
	for i := range tools {
		tools[i] = readOnlyTool(fmt.Sprintf("tool_%05d", i))
	}
	store.WitnessPage(t.Context(), "large", "", tools, "")
	require.Equal(t, WitnessMatched, store.MatchesWitnessed(t.Context(), "large", tools[len(tools)-1].Name, readOnly))

	tools = append(tools, readOnlyTool("over_limit"))
	store.WitnessPage(t.Context(), "large", "", tools, "")
	require.Equal(t, WitnessRecordMissing, store.MatchesWitnessed(t.Context(), "large", tools[0].Name, readOnly))
}

func TestSessionToolWitness_OutlivesFifteenMinutesWithoutRelisting(t *testing.T) {
	t.Parallel()

	s, mr := redisWitnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("reader")}, "")

	mr.FastForward(15*time.Minute + time.Second)
	require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "reader", readOnly))
}

func TestSessionToolWitness_SteadyCallsSlidePastTwentyFourHours(t *testing.T) {
	t.Parallel()

	s, mr := redisWitnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("reader")}, "")

	// One call every 20 hours for three days: each call lands inside the
	// window the previous one refreshed, well past the record's first 24h.
	for range 4 {
		mr.FastForward(20 * time.Hour)
		require.Equal(t, WitnessMatched, s.MatchesWitnessed(t.Context(), "g", "reader", readOnly))
	}
}

func TestSessionToolWitness_ExpiresAfterTwentyFourIdleHours(t *testing.T) {
	t.Parallel()

	s, mr := redisWitnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("reader")}, "")

	mr.FastForward(24*time.Hour + time.Second)
	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "g", "reader", readOnly))
}

func TestSessionToolWitness_RefusedCallDoesNotSlideTheTTL(t *testing.T) {
	t.Parallel()

	s, mr := redisWitnessStoreForTest(t)
	s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("reader")}, "")

	mr.FastForward(20 * time.Hour)
	require.Equal(t, WitnessToolNotListed, s.MatchesWitnessed(t.Context(), "g", "unlisted", readOnly))

	mr.FastForward(4*time.Hour + time.Second)
	require.Equal(t, WitnessRecordMissing, s.MatchesWitnessed(t.Context(), "g", "reader", readOnly))
}

func TestSessionToolWitness_OneKeyPerGrant(t *testing.T) {
	t.Parallel()

	s, mr := redisWitnessStoreForTest(t)
	for range 5 {
		s.WitnessPage(t.Context(), "g", "", []WitnessedTool{readOnlyTool("reader")}, "")
	}
	s.WitnessPage(t.Context(), "other", "", []WitnessedTool{readOnlyTool("reader")}, "")

	require.Len(t, mr.Keys(), 2)
}
