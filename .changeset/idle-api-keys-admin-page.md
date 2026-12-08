---
"server": minor
"admin": minor
---

Staff can dry-run the daily idle API key revocation from a new Idle keys tab on the admin app's Revoke API keys page. It shows a snapshot of idle keys by organization, with each kill switch read afterwards, and downloads it as JSON. Staff can also run it now: the run happens in the request with the same kill switch and audit log as the daily run, and the page lists every key it revoked, also when the run stops early. Each key's audit entry is the same as the daily run's. The daily schedule is unchanged.
