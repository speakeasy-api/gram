---
"server": patch
---

A user-info cache fill rereads the user's platform-admin status and organization memberships from the database after it writes the cache entry, and deletes the entry when they differ or cannot be read, so organization memberships removed during a fill are not cached afterwards. Session validation derives organization membership, email and platform-admin status from one user-info read.
