---
"server": patch
---

The Claude Code hooks endpoint (`/rpc/hooks.claude`) now records an event only when the request carries a valid API key and project, or a valid device-agent token. A request without valid credentials still gets an allow response, so the hook script never blocks tool calls, but the event is not recorded, buffered, or attributed to any organization.
