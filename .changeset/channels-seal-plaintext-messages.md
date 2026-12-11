---
"server": patch
---

The hourly Channels cleanup now encrypts message bodies that were stored before Channels message encryption, including messages retention has already removed, with the organization's own key, and clears their plaintext.
