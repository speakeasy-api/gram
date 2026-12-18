---
"server": minor
"admin": minor
---

Staff can now change the speed limit of the chat transcript backfill from the admin page "Chat transcript backfills": the most messages a run seals a second, all chunks together. A running backfill reads the limit again every few seconds, also while a chunk waits, so a change applies within seconds with no restart. The limit is 300 a second until staff change it, and can be set from 50 to 3,000. When the worker cannot read the limit, it keeps the last one it read, or 300 before it read any. When the page cannot read it, it still shows the run and lets staff save a new limit. The run's rate on the page is now labeled as an average.
