---
"server": patch
"dashboard": patch
---

An organization that another Speakeasy application, such as the registry, created in the shared identity provider now starts disabled and behind the book-a-demo gate when Speakeasy first mirrors it, from either the WorkOS organization webhook or the login membership sync. Staff enable it from the admin dashboard. The disable is recorded as `organization:disabled_on_creation`. Existing organizations are not changed.
