---
"server": minor
"admin": minor
---

Staff can now revoke stale OAuth clients registered on user session issuers from a new Stale session clients page in the admin dashboard. A client is stale when nobody has signed in, refreshed, used a token or consented through it for the chosen idle period (at least 30 days). The page previews how many clients would be revoked, by organization, and one confirmed button revokes them all in a single transaction and closes their remaining sessions, as a single client revoke does. Unlike a single client revoke, it leaves upstream grants intact, because a grant belongs to the person and their other clients may still use it. Clients bound to assistant runtimes or workloads, clients resolved from a Client ID Metadata Document, and clients with a session whose refresh or access token has not expired are never revoked. The revoke writes nothing to customer audit logs; it is recorded in the staff log instead. If the revocable clients changed since the preview, even with the same count, nothing is revoked.
