---
"server": patch
---

The local Functions provider (`--functions-provider=local`) starts only when `--environment` is `local`; the server, worker, MCP and private ingress commands exit with an error otherwise. The local runner process receives an allowlisted environment (`PATH`, `HOME`, temporary directory, TLS certificate paths, its logging and concurrency settings, and its function identity) instead of the server's full environment.
