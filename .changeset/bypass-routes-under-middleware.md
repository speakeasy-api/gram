---
"server": patch
---

`/healthz`, the marketplace proxy (`/marketplace/*`) and the hooks release proxy (`/hooks/releases/*`) now pass through request logging, tracing and recovery like every other route. The two proxies also pass the host check, so requests for them on an unknown host are refused. Marketplace tokens in the URL path are redacted in logs and trace spans.
