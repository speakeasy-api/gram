---
"dashboard": patch
---

The GitHub Actions setup now checks whether the project the generated workflow names has its own GitHub issuer, even while the agent's servers are still loading or could not be read. Only the projects those servers are in wait for them, and a failed read still says those projects were not checked.
