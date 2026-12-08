---
"server": patch
---

The "Couldn't connect" page now says the MCP client isn't allowed only when the request was refused with an OAuth client-refusal code. People without access to a server, including accounts the organization hasn't provisioned, are told to ask an administrator for access. When the provider refused a server's sign-in setup itself, or the server's sign-in setup isn't finished, the page says an administrator has to fix it. A refusal of the connection rather than the client, such as an agent that lost access, says the connection isn't allowed and asks an administrator. A gateway reached outside its custom domain asks for the correct server URL. Expired sign-in links and faults in Speakeasy say so. A failed reconnect in a Speakeasy dashboard popup says to close it and try again from the dashboard. Other failures show a general message that says to try again.
