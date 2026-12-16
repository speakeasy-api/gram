---
"server": minor
---

Platform MCP catalogue results now mark a server as already in the project when a live server there proxies the same URL, however it was added, including servers added in the dashboard. MCP server search finds a remote server by the URL it proxies. `find_mcp` and `get_mcp` no longer return `source.provider` or `source.reference`, and search no longer matches a catalogue reference.
