---
"server": patch
"dashboard": patch
---

In Authorization Servers, you can add, replace, or clear encrypted static headers on a project or organization Authorization Server. Speakeasy sends them with every request it makes to that server, including discovery, registration, token exchange, refresh, user info, introspection, and revocation. Every endpoint except the authorization endpoint must use HTTPS on the issuer’s host. Header values are encrypted only with your organization’s encryption key, and Speakeasy never sends a request without them when that key is unavailable. The API returns header names without their values.

The Authorization Server forms now look up an issuer’s endpoints automatically. Endpoints the issuer publishes are kept up to date and can’t be edited; when none can be read, the form says why and you can enter them. Each section of the settings page has its own Save button.
