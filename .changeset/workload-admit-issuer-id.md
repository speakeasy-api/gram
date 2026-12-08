---
"server": minor
"dashboard": patch
---

`workloadIdentities.admitSubject` accepts an optional `issuer_id` to admit under exactly that trusted issuer. The issuer must be at the tier being written, or an organization issuer a project-scoped rule inherits. Its stored URL must be the request's issuer URL exactly as written, because a token's iss is verified against the stored URL exactly, it must be the only issuer at its tier those assertions match, and an inherited issuer must not be overridden by a matching project issuer. These checks run inside the admission's transaction; when one fails, nothing is written. The returned ids are optional, so a client can read a response from a server that predates them. `admitSubject` now also returns the ids of the admission it created and the issuer it bound, and `registerIssuer` returns the id of the issuer it registered. The dashboard's GitHub Actions setup uses these to bind every rule to the issuer it expects, including an inherited organization issuer, to refuse an issuer whose stored URL GitHub's tokens would not match exactly, and to roll back and replace exactly the rows it created.
