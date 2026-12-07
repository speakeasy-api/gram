---
"server": minor
"dashboard": minor
---

Let organization admins choose how the device agent offers the organization gateway. `agent.updateConfiguration` accepts `organization_gateway` set to `required`, `preferred`, `opt_in`, or `unavailable`, and the Fleet configuration tab has a matching setting. The Organization Gateway page shows the saved mode and links to it. Unset means `unavailable`, so existing organizations see no change.
