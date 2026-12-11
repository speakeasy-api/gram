---
"server": patch
---

Record WorkOS membership identifiers on active organization memberships during invitation acceptance and organization provisioning, look up and delete missing WorkOS memberships when an administrator removes a member, invalidate cached user info on member removal, and prevent login sync and WorkOS membership events from restoring administrator-removed members. Removing a member revokes their pending invitation, an invitation issued before the removal cannot restore them, and login sync leaves alone memberships that changed while it read WorkOS.
