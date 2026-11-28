---
"server": patch
---

Stop function runner tokens from authenticating while their organization is disabled. Disabling an organization now also cuts off its function runners' calls to the server, and enabling it again restores them. Runner tokens of a deleted project are refused as well.
