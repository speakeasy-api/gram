---
"server": minor
---

Count every dynamic client registration request for MCP sign-in with a new `dcr.registrations` metric, tagged by outcome (`registered`, `invalid`, `malformed`, `error`, `rate_limited`, `denied_redirect_host`), a bounded reason, the registered auth method, and the attachment scope of the sign-in issuer (project, organization, or global). Registration logs now name the issuer and organization, malformed registration requests are counted and logged, and the `oauth.flow.*` metrics record whether each sign-in came from a dynamically registered, metadata document, or first-party client.
