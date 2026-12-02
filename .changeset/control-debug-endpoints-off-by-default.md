---
"server": patch
---

The control server no longer exposes `/debug/pprof` or `POST /panic` by default. Set `GRAM_CONTROL_DEBUG_ENDPOINTS=true` (flag `--control-debug-endpoints`) to turn them on for a debugging session. `/healthz` and `/livez` are unchanged.
