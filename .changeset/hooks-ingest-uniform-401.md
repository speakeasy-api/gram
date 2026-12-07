---
"server": patch
---

`hooks.ingest` now refuses a request without a credential with the same 401 it returns for a rejected one, and checks credentials before validating the payload. Hook senders already skip the request on a machine that never signed in, so they are unaffected.
