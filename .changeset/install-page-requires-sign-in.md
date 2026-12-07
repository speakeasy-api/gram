---
"server": patch
---

MCP install pages now require sign-in. A signed-out visitor goes to the dashboard login page and comes back to the install page afterwards, including from a bare MCP URL opened in a browser. People without an account must create one to open a shared install link. Any signed-in user can see a public server's install page, except on a custom domain: there the link names the domain, and users whose active organization does not own that domain get "not found". A private server's or gateway's install page is shown only to users whose active organization owns it and who can read it. If the session can't be checked, the page shows an error instead of sending a signed-in user back to login. Link previews no longer show the server's name.
