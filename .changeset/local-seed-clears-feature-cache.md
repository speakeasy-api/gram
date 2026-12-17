---
"server": patch
---

The local demo seed (`demo-seed --local`) now clears the organization's cached feature flags, so a running local server shows the seeded entitlements straight away instead of after the 15-minute cache expiry. It used to delete keys without the typed cache's suffix separator, which matched nothing.
