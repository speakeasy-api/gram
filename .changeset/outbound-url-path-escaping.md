---
"server": patch
---

Outbound HTTP client and redirect URL builders escape untrusted path segments with `url.PathEscape`, reject empty or dot segments (literal or percent-encoded), and verify the joined path stays under the configured base URL. Shared skill page redirects validate the share token format before redirecting.
