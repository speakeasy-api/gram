package openrouter

import (
	"github.com/speakeasy-api/gram/server/internal/ratelimit"
)

const (
	// judgeRateLimiterName namespaces the shared judge bucket. All judges
	// (riskjudge, pijudge, chat analysis, skill efficacy, skill suggestions)
	// share one limiter — same name, keyed by JudgeRateLimitKey — so their
	// combined call rate is what gets capped, not each judge in isolation.
	judgeRateLimiterName = "openrouter-judge"
	// judgeRatePerMinute and judgeRateBurst keep the rolling-minute peak
	// (rate+burst) at the 300 requests-per-minute ceiling OpenRouter applies
	// per (account, model) to shared-capacity models — the binding constraint
	// for platform traffic, observed on gemini flash — and per (key, model)
	// otherwise. Enforced through the Store, so this is the fleet-wide cap,
	// not the per-replica backstop the in-memory limiters could only manage.
	judgeRatePerMinute = 250
	judgeRateBurst     = 50
)

// NewJudgeRateLimiter returns the shared rate limiter guarding billable LLM
// judge calls. Pass it to every judge; each keys with JudgeRateLimitKey so
// calls that spend the same OpenRouter capacity draw from one bucket. Build it
// from a Redis Store in production so the cap holds across replicas; a memory
// Store suffices for tests.
func NewJudgeRateLimiter(store ratelimit.Store) *ratelimit.Limiter {
	return ratelimit.New(store, judgeRateLimiterName, ratelimit.PerMinute(judgeRatePerMinute).WithBurst(judgeRateBurst))
}

// JudgeRateLimitKey is the bucket key for a judge call, scoped to the
// OpenRouter capacity the call spends. Every organization's key belongs to
// the one platform OpenRouter account, and OpenRouter's shared-capacity
// ceilings apply per (account, model) across all of that account's keys, so
// calls bucket per model, independent of the organization.
func JudgeRateLimitKey(model string) string {
	// The completion path normalizes the model through ResolveModel, so bucket
	// under the model that is actually called — otherwise de-listed request ids
	// would each get their own bucket while spending one model's capacity.
	if normalized := ResolveModel(model); normalized != "" {
		model = normalized
	}
	return "model:" + model
}
