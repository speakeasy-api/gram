---
"server": patch
"dashboard": patch
---

Claude Tag setup now asks for the organization ID in the form Claude's tokens carry, which starts with `org_`, and refuses anything else. The step links to Claude Tag's Federated agent access settings and names the field to copy, Tenant ID for tokens. Previously it pointed at Claude's organization settings, whose UUID was accepted while the `org_` form was refused, so the rule saved cleanly and every sign-in from Claude was then refused.
