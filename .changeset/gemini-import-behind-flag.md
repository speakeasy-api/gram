---
"server": patch
"dashboard": patch
---

The Gemini Conversations import is now behind a feature flag while it is rebuilt to work without an uploaded service account key. With the flag off, the dashboard hides it, the server refuses setup and retries, and scheduled syncs stop calling Google. Admins can still view and delete a saved connection.
