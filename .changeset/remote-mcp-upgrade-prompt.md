---
"server": minor
"dashboard": minor
---

An MCP server installed from the catalogue now shows an "Upgrade available" banner on its overview when the catalogue entry has a newer default version. When the new version signs in the same way, admins can upgrade in place; the confirmation warns that people who signed in through the old URL may need to sign in again if the server's URL changes. When the versions sign in differently, the banner explains why and points to reinstalling from the catalog. The remote MCP API adds `catalogue_version` and `upgrade` to remote MCP servers and a `remoteMcp.upgradeServer` method.
