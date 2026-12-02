---
"server": patch
---

The Claude Code hooks endpoint (`/rpc/hooks.claude`) now records an event only when the request carries a valid API key and project, or a valid device-agent token. A request with no credentials, or with an API key that fails to authorize, still gets an allow response, so the hook script never blocks tool calls, but the event is not recorded, buffered, or attributed to any organization, and policies are no longer enforced for it. A refused device-agent token and a denied agent key still get errors.
