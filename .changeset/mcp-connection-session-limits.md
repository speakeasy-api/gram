---
"server": minor
"dashboard": patch
---

An Authorization Server's Clients can now limit how long the connections made through them stay usable, once limits are set on the Client. Setting them arrives with the session controls in the management API and dashboard; until then nothing changes. There are two limits. The inactivity timeout (at least one hour) counts from the last time Speakeasy sent the connection's token to the resource behind the MCP server. The maximum duration counts from when the person authorized the connection. A connection past either limit is refused and the person is asked to reconnect, and Connections shows it as needing reconnection. Expired connections are no longer refreshed in the background or attached to agents. For connections authorized before this release, the inactivity timeout counts from their last recorded use, or else from when they were authorized or created, and the maximum duration counts from when they were authorized, or from when they were created if that is unknown.
