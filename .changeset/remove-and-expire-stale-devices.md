---
"server": minor
"dashboard": minor
---

Organization admins can now remove a device that stopped reporting from the device list: an MDM device the MDM no longer lists, or a machine whose agent went quiet. A device that still reports can't be removed, because it would come back on its next sync or report. A removed agent machine comes back if its agent reports again. Devices that stopped reporting more than 90 days ago are now removed automatically every day. Each removal is recorded in the audit log, as `device:remove` for an admin and `device:expire` for automatic removal. The coverage total no longer counts devices the MDM has stopped listing; they are still counted under missing.
