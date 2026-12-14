---
"server": patch
---

Agents using an API key on a project or custom gateway are now served by the connections attached to them. Previously the gateway missed those connections and tried the connections of whoever issued the key, so servers that need a sign-in reported that their connection was unavailable.
