---
"server": patch
---

AI integration API keys and Anthropic inference signing secrets are now stored only under each organization's own encryption key. The first save creates the organization's key if it has none. Keys saved before are not copied and no longer read: they stay in place, unchanged, and show as unset until an admin enters them again. Until then, usage polling skips those integrations, and an enabled inference hook denies requests. When an admin enters a key again, each sync resumes where it stopped, as long as the scope is unchanged and the position is under 30 days old. Model provider keys and Speakeasy-managed OpenRouter keys are unchanged.
