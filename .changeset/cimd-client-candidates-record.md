---
"server": patch
---

Issuers that accept any client now remember clients the AI client catalog does not cover, so staff can review them later. A client is recorded only after it completes a token exchange, once per client, with the issuers that saw it. On a public server that exchange can happen without a user signing in. A one-time startup backfill records the clients these issuers already know that still have a live session. Sign-in behaves exactly as before, even when recording fails.
