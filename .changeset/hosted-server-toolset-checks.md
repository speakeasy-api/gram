---
"server": patch
---

Setting a hosted MCP server to need no upstream authentication, and listing a server's client registrations, evaluate permissions with one rule: a grant on the server's id or on the toolset that backs it in the same project, with an effective block on either refusing. The listing reads the backing and the registrations from one snapshot, and the hosted setting checks the backing again under the server lock. A Slack click on an access request DM whose decision or reload runs out of time reads the request again and shows it as it stands, or replies with a note when it is still pending.
