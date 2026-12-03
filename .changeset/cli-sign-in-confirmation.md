---
"server": minor
"dashboard": minor
---

Require explicit user confirmation on the Speakeasy CLI, hooks, and device sign-in page before switching organizations or authorizing a one-time PKCE code. Display server-derived organization, project, access scope, and loopback destination details before approval, refuse sign-in links without a valid S256 PKCE challenge or loopback callback URL, enforce loopback callback validation and confirmed organization matching on `cliAuth.authorize`, support `key_scope=hooks` in `cliAuth`, and use PKCE `S256` and `cliAuth.redeem` for `speakeasy-hooks` browser sign-in.
