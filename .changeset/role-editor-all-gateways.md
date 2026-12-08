---
"dashboard": patch
"server": patch
---

The role editor now lists every gateway in the organization, including gateways the admin editing the role cannot see themselves. Before, unticking one server in a project-wide View rule rewrote the rule without the gateways the admin could not see, so the role silently lost access to them. The list comes from a new `metaMcp.listForOrg` endpoint that only organization admins can call; it returns each gateway's id, name and project.
