---
"server": minor
"dashboard": patch
---

MCP sign-ins that Platform MCP setup created can now be moved to the authentication host and consolidated like any other. The issuer migration preflight no longer returns `platform_owned`, and the consolidation dialog no longer shows that blocker. Dashboard tabs opened before this change need a reload to run a consolidation preflight.
