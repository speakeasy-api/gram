---
"server": patch
"dashboard": patch
---

Make the shared demo organization read-only. Every change a demo visitor tries is refused with one clear "This demo is read-only" message, while every page stays readable: admin pages open through a new demo-only `org:demo_admin_read` scope, and the project home shows the overview without the Project Assistant. Other organizations are unaffected.
