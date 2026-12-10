---
"dashboard": patch
---

An MCP server's settings no longer change session length. Session length belongs to the MCP sign-in, so the server's Sign-in method section only picks the MCP sign-in, shows the session length it gives new sign-ins (for example "New MCP sessions end after 1 week without a token refresh, and last at most 45 days."), and links to that MCP sign-in's settings, where org admins change it. The summary and link follow the MCP sign-in chosen in the picker, so they describe a new choice before it is saved. Client access and self-registration stay on the server page; while a different MCP sign-in is picked but not saved, they are locked and name the saved MCP sign-in they would change.
