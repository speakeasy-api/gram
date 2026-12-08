---
"server": minor
"dashboard": patch
---

Add `workloadIdentities.agentSignIn`, which lists every rule that signs a workload in as one agent, at the organization tier and in every project, with each rule's project slug, whether a wildcard rule is dormant, and whether a project rule under the organization's issuer is shadowed by the project's own issuer at a matching URL. Rules in deleted projects are left out. `complete` is true when every project was read; an API key reads only its own project and the organization tier, so its answer is incomplete. It requires workload:read and read access to the agent. The dashboard's credentials wizard and agent identity page use it to decide whether the agent can be issued a key and whether its rule lives in another project, instead of reading two projects' policies.
