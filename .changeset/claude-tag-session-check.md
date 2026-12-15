---
"dashboard": patch
---

The last step of Claude Tag setup, "Check it worked", now watches for Claude from Speakeasy's side instead of only describing what to do. It shows Waiting until a Claude Tag sign-in that matches the agent's access rule arrives after the step was opened, then Confirmed, which is what shows the setup works. It separately confirms when a Claude Tag conversation is listed under the agent. When Claude Tag conversations are reaching the project without being linked to any agent, it warns and says why: Claude's hooks sign in with a key shared by the whole organization, so the conversations are recorded without being listed under an agent, and linking them needs hooks that sign in as the agent. Previously the agent's sessions stayed empty and nothing explained it.
