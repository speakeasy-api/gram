---
"server": patch
---

Refuse an OAuth Client ID Metadata Document URL or a `jwks_uri` whose host is a public request-capture service (webhook.site, interact.sh, requestbin and the rest of the existing redirect URI list). Previously the rule covered only redirect URIs, so a client could still identify itself by a document hosted on one of these services, or point its key set at one. A client already stored with such a URL stops resolving.
