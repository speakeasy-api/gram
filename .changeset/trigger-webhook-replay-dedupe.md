---
"server": patch
---

Deduplicate GitHub and Linear trigger webhook deliveries on the trigger instance and a SHA-256 digest of the signed request body. GitHub deliveries are held for 31 days once Temporal confirms the dispatch. The GitHub trigger checks `X-GitHub-Event` against the signed payload shape for every supported event type, and the Linear trigger requires a signed `webhookTimestamp` within five minutes. Duplicate deliveries receive HTTP 200, are logged at info level, and are not dispatched.
