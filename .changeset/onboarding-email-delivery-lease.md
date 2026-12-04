---
"server": patch
---

Hold each enterprise admin onboarding email recipient with a two-minute lease owned by the sending request, so a claim left by a stopped request expires and a retry delivers the email under the same provider idempotency key. Bound each onboarding recipient in the request schema to the 254-byte mailbox limit. Validate invitation, setup-task assignee, and onboarding recipient addresses with one shared rule: a bare ASCII mailbox of at most 254 bytes with a dot-atom local part of at most 64 bytes and a domain of hostname labels (letters, digits, and inner hyphens, at most 63 bytes each) whose top-level label is not all digits.
