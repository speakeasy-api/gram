---
"server": minor
---

The Platform MCP client admission tools now read and change the issuer an MCP server signs in through now, including organization-managed and shared issuers, instead of refusing anything but a dedicated project issuer. Access follows the issuer. A project issuer is read with project read and changed with project write. An organization-managed issuer is read with organization read and changed with organization administration. Changing a mode now needs that write access too. The tools report what else signs in through the issuer, including the organization gateway, to callers who can read it.
