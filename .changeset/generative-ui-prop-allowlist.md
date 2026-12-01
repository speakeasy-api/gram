---
"dashboard": patch
---

Harden the generative UI renderer in Speakeasy Elements. A `ui` code block in an assistant message can now set only the documented props of each component, and each prop is checked against its type. Raw HTML, event handlers, inline styles, `className`, `id`, and URLs that are not `http:` or `https:` are dropped. A block that nests deeper than 20 levels or holds more than 2000 components shows the invalid structure notice instead of rendering.
