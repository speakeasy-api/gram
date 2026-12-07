---
"server": patch
---

Deleting an agent identity now withdraws its workload sign-in rules and agent assignments in the same transaction, with the same audit entries and device-key cleanup as withdrawing a rule directly. Previously the rules stayed live after the agent was gone, so the same subject could not be admitted to another agent and the dashboard had no page left to remove them from. Revoking an agent still keeps its rules.
