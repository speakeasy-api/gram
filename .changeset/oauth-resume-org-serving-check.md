---
"server": patch
---

Enforce organization serving eligibility on OAuth resumption, shared authorization server endpoints, connection recovery, remote login completion, and stored gateway Code Mode refreshes. Unserved organizations receive 404 or equivalent refusal responses without persisting sessions, consents, clients, or upstream tokens.
