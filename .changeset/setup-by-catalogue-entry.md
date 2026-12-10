---
"dashboard": patch
"server": patch
---

Remote MCP servers now report the catalogue entry they were installed from (`catalogue_entry`). Guided setup for Slack, GitHub and Salesforce finds installs by that entry, so it keeps working after an upgrade to a catalogue version with a new URL.
