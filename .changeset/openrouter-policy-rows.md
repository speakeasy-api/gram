---
"server": patch
---

Organizations that use OpenRouter through federated access tokens now get a policy-only row in `openrouter_api_keys` on first use: it holds their monthly limit and disable causes but no key material or key hash. Trial demotion, billing lockdowns, admin locks, limit refreshes and spend caps therefore apply to them as they do to organizations with their own key, entirely locally, since there is no upstream key to update. Their usage is read from the usage ledger. Such a row is never given a key of its own: without federation, its inference is refused.
