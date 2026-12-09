---
"dashboard": minor
"server": minor
---

New MCP sign-ins now default to a 1-week inactivity timeout and a 45-day maximum. A session ends after 1 week without a token refresh, and at most 45 days after sign-in, or sooner if the person chooses a shorter length when they sign in. Refreshing only resets the inactivity timer, so a client that refreshes in the background stays signed in until the maximum. This applies to sign-ins created by MCP server setup, provider setup, the OAuth wizard, Okta sign-in setup and the Platform MCP. Project members can create an MCP sign-in with these limits or tighter ones without `org:admin`; a longer inactivity timeout or maximum still needs `org:admin`. Existing MCP sign-ins are unchanged.
