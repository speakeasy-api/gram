---
"server": patch
---

The plugins list and plugin reads no longer fail for the whole project when one plugin server has no usable address; that server now comes back with an `address_issue` reason, and publishing still refuses it.
