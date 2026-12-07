---
"server": patch
---

Every device agent request made with an API key now checks the "Use the device agent" permission, and signing a member in on the device agent checks a new "Sign members in on the device agent" permission. Existing keys are not enforced yet, so nothing changes for them today.
