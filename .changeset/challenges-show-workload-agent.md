---
"server": patch
"dashboard": patch
---

Authorization challenges from a workload that signs in as an agent now show that agent: its name and avatar, with a link to the agent's identity page. The workload identifier appears only in the tooltip. A workload whose agent is no longer assigned or has been deleted shows as "Unknown agent".

- Challenges and challenge buckets return `agent_id` for agent principals and for workloads that resolve to a live agent.
- Choosing an agent in the Everyone filter also returns the challenges its workloads raised, and the agent's identity page and the `list_agent_authorization_checks` Platform MCP tool count them as the agent's.
- The review drawer for a workload challenge names the agent and links to its access settings. Dismissing the challenge works as before.
