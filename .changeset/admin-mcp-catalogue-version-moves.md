---
"server": patch
---

The staff Admin MCP can move customer MCP servers from one catalogue version to another, for when a provider retires an endpoint. `list_catalogue_version_installs` finds the servers on a version across organizations, with each server's URL and, given a target version, the URL a move would set. `move_catalogue_version_installs` moves exact servers in one project to the target version's URL through the same checks as a customer URL change. A move is refused when the versions' sign-in settings differ, when the target URL is templated, when the organization's admission policy would refuse the new URL, or when a server's new endpoint can't be chosen safely.
