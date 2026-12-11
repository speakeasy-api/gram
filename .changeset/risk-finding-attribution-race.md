---
"server": patch
---

Risk findings no longer lose their user, chat and team when the finding is written moments after the chat message it points at. The findings writer now reads chat message attribution from the primary database, and a finding less than two minutes old whose message can't be found is retried instead of being saved without a user.
