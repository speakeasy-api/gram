---
"server": patch
---

When Vanta ends a sign-in, Speakeasy now asks the person to sign in again instead of telling them to contact their administrator. Vanta answers the refresh of an ended sign-in with `unauthorized_client`, and from Vanta's issuers only that answer is now handled like `invalid_grant`. Pressing Refresh on the connect page after a sign-in has ended now shows the reconnect prompt instead of an error page, for every provider.
