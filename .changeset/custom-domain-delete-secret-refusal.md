---
"server": patch
---

Deleting a custom domain now removes its routes when Kubernetes refuses the worker's access to the domain's TLS Secret. Before, a refused write to the Secret stopped the deletion early, so the deleted domain kept routing.
