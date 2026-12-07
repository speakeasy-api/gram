---
"server": patch
---

After signing in from a private MCP server's or gateway's install page, including a bare MCP URL opened in a browser, you come back to the install page. If the session can't be checked, these pages show an error instead of the login page. Search engines no longer index them and link previews no longer show the server's name. A signed-out visitor to an install page is sent to login unless it is a public server's page, so a missing server looks the same as a private one. Public install pages stay open to everyone, except that a custom domain with an IP allowlist only admits allowed IPs. Their link preview and canonical URLs now point at the install page itself, `/mcp/<slug>/install`, on the custom domain when the page was opened there. A public server's page opened from a dashboard link that names a private network or custom domain is not indexed. Install pages are no longer cached.
