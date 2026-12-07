---
"server": patch
---

A role that can read some MCP servers now sees the gateways it can read: in the gateway list, on a gateway's page and member list, in Command K, and on the gateway's private install page. It also sees the traffic charts of tunnels its servers use. Before, these asked for read access on every server in the project and returned "permission denied". A block on a gateway hides it everywhere, and a block on a server hides it from the member lists of gateways that include it. People who can read every server see the same as before.
