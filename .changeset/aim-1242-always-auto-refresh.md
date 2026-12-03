---
"server": minor
"dashboard": minor
"admin": patch
---

Automatic refresh of OAuth connections is now always on for every organization. The automatic session refresh policy setting is gone from the dashboard, the API (`productFeatures.setRemoteSessionAutoRefreshPolicy`), the staff admin dashboard, and the Admin MCP. Consent screens show auto refresh as on, and the background keepalive refreshes every eligible connection whatever its stored preference, except in disabled organizations.
