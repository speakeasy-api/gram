---
"server": patch
---

When an app sends an MCP refresh token that was already used while the person's sign-in is still active, Connection Logs now record "The app used an old or unknown sign-in" and name the person, instead of saying the connection was ended. The app gets `invalid_grant` with "refresh_token is unknown or already used". Sign-ins that were ended or expired keep their reasons.
