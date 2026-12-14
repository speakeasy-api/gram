---
"server": patch
"dashboard": patch
---

Enforce a shared trailing one-hour send budget per organization and per recipient on access-request, invitation, and setup-task assignment emails; require a signed-in user session for `access.requestAccess`; return `429 rate_limit_exceeded` from `organizations.sendInvite` and leave no pending invitation when the invitation email exceeds the budget; deduplicate setup-task assignment emails by a timestamp-free idempotency key before they spend send budget; and enroll invited users in the mailing audience after invitation acceptance.
