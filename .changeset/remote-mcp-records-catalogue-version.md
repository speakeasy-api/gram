---
"server": patch
"dashboard": patch
---

Installing an MCP server from the catalogue now records which catalogue entry and version it came from, so later work can offer admins an upgrade when a newer version is published. A `remote-mcp-catalogue-origin` operator command backfills existing installs whose URL matches a catalogue version's remote.
