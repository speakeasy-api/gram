---
"server": minor
"dashboard": minor
---

Changes to a skill now go through change requests. Anyone who can edit a skill proposes a change, with a title, an optional description, and the new SKILL.md and files. Reviewers see it on the skill's new **Change Requests** tab, with a diff against the version it was based on, and can edit, merge or close it. Merging records the change as the skill's next version. A change request whose base is no longer the current version is marked out of date. The `add_skill_version` Platform MCP tool is replaced by `propose_skill_change`.
