---
"server": patch
"dashboard": patch
---

Rank authored skill versions above captured versions across shared skill endpoints and skill state reads (`skills.get`, `skills.list`, `skills.getShared`, and custom-domain share pages), and update a skill's summary from a captured version only when that version is the skill's ranked current version. Re-recording a captured version promotes it to authored and writes a `skill:promote_version` audit event.
