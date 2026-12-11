---
"server": patch
---

Support and impersonated sessions outside the demo organization can now read MCP connection health instead of getting 403. A support session reads the whole project; an impersonated session reads what the member reads. People are removed on the server: each response numbers people ("Person 1") with no name, user id, email or network, people and network filters are refused, and results carry `people_hidden: true`. Tool logs, chats and the Platform MCP's connection reads stay refused to these sessions.
