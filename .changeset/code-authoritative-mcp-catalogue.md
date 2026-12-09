---
"server": minor
---

The MCP catalogue in the repository is now the source of truth for the entries it contains. On deploy, the startup seed replaces each of those entries' registry records and published state with the repository copy, keeping row IDs and first publication times, and logs every part it replaced as drift. All entries are written in one transaction, so a failure changes nothing. An empty Okta sign-on mode list in the repository is now written instead of dropped. The admin registry editor and Admin MCP refuse to create, edit, publish or unpublish those entries and point at the repository instead. Uploaded light and dark catalogue icons, and entries not in the repository such as promoted ones, are unchanged and stay editable.
