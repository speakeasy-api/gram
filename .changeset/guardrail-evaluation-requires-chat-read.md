---
"server": patch
"dashboard": patch
---

Evaluating a prompt guardrail against a chat (`riskEvals.evaluate`) now requires an enforced RBAC grant, org admin, and read access to that chat: a `chat:read` grant covering it, or, for a signed-in member, owning the chat or, for an agent-only chat, owning or holding `agent:write` on its agent. Outside the demo organization, it is refused in support and impersonated sessions.

Tool approval reads (`risk.listApprovals` and `risk.getApproval`) return the call's arguments and the agent's reason only to callers with an enforced RBAC grant that are not in a support or impersonated session (the demo organization keeps them in those sessions). Other authorized callers still receive the request, with `content_withheld` set, an empty preview, no reason and `can_decide` false. For those callers, `risk.decideApproval` returns 403. The dashboard shows withheld arguments and reasons as withheld.
