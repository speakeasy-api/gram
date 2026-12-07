---
"server": patch
---

A sign-in waiting on a key set fetch that another request started no longer fails when that other request hangs up: it gets the shared fetch's result. If something inside Speakeasy fails unexpectedly during that fetch, the requests waiting on it fail and the next fetch starts fresh. ID-JAG, `private_key_jwt` client, and workload grants answer that failure as a server error instead of a rejected credential.
