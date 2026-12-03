---
"server": patch
---

Ordinary API keys can no longer change organization settings that need an organization admin. Creating, changing or deleting organization remote identity providers, their clients and sessions, MCP approval decisions and research, data export destinations and routes, risk policies, detection rules, exclusions, false positive marks, quarantine releases and bypass decisions, budgets, and skill efficacy settings now return 403 to an ordinary API key, including one bound to a single project. Use a signed-in organization admin for these changes. Reads are unchanged, and agent API keys keep the permissions their grants give them.
