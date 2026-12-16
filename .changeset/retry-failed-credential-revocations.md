---
"server": patch
---

Revoking removed credentials at their Authorization Server is now retried when the first attempt fails in a way that can recover: the Authorization Server could not be reached, was temporarily unavailable or limited the request rate, the organization's encryption key could not be used, the platform hit a temporary internal error, or a bulk removal ran out of time before reaching the credentials. Before, the revocation was tried only once and the Authorization Server kept the grant active until it expired. Retries run every 15 minutes and stop when the revocation succeeds or is refused, when the grant expires, when the same person connects again, when the Client or its Authorization Server has changed since the removal, or 90 days after the credentials were removed.
