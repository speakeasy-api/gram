---
"server": patch
---

The organization gateway now says why it refuses workloads and agents: it serves people only, and they can use a project gateway or connect to the server directly. The refusal keeps the same OAuth error code and adds that explanation as its `error_description`. An agent or workload session, or a verified principal credential of the organization, refused there is recorded in Connection Logs as `organization_gateway_people_only`, with the admin as who acts, instead of an invalid sign-in. A session minted for another server still fails its audience check first and is recorded as before. A refused workload assertion grant is explained but not recorded, because nothing authenticates the caller at that point. A workload token refused because the server cannot carry a workload session now says what is missing instead of "assertion is invalid".
