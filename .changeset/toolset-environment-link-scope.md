---
"server": patch
---

Linking a toolset to an environment (`environments.setToolsetLink`) now requires the toolset to be in the caller's project and returns `not_found` otherwise. A project can no longer replace or take the environment link of a toolset in another project or organization.
