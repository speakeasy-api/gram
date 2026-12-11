---
"server": patch
---

Organizations that have never stored an OAuth client secret or session token now protect them with their own organization encryption key from the first write. The first write for each kind of value creates the organization's key and records it as fully moved to that key, so no copy is ever stored under the platform key. An organization that already holds values without a recorded transition is enrolled for a dual write instead, so its existing values stay readable until they are moved. If the key cannot be created, the write fails instead of falling back to the platform key. Organizations that already moved to their own key, and values that belong to no organization, are unchanged. Environments without organization encryption, such as previews, keep using the platform key.
