---
"server": minor
---

Exported intent-policy assessments now carry the content they judged, so each Parquet row can be read on its own. Every `gram.intentpolicy.v1.Assessment` row adds the tool call's arguments and the text and model of the assistant message that made the call. Detected secrets are masked before publishing and the row says when something was masked; if the scan fails, the content is left out and the row is marked withheld. Arguments and message text are each cut to 1 MiB, with flags and original sizes recording any cut. Masking and publishing happen in the background and never delay or fail the analysis.
