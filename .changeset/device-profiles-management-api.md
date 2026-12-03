---
"server": minor
---

Adds the deviceProfiles management API for device config profiles. Admins can create, update and delete profiles that configure Claude Code on managed devices (an inference endpoint, or env and permissions settings, at the user or managed layer), replace the ordered rule list that assigns profiles to audiences, and check the settings a person's devices would receive, with the rule behind each value. Rule lists come back with a warning for any rule that contributes nothing. Every change is audit-logged. Devices do not receive these settings yet.
