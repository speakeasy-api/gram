---
"server": patch
---

The plugin marketplace Git proxy no longer logs an error when a Git client disconnects before its request is answered. Those requests are now logged at info level with the reason `client_disconnected`. A cancellation while the client is still connected is still logged as an error.
