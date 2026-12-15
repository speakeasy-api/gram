---
"server": patch
---

Declare the 254-character limit and the email format on the `organizations.sendInvite` email and the setup-task assignee email in the request schema. Retry the enterprise admin onboarding "sent" marker write after a delivered email, so the repeat suppression window starts at the first delivery. If every attempt fails, the delivery lease blocks repeats until it expires, and a later request that the provider deduplicates starts a new suppression window.
