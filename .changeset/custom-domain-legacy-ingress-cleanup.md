---
"server": patch
---

Custom domain reconciliation and deletion remove a domain's unhashed-name primary, root and well-known root Ingresses when the domain is bound to its hashed resource names. An Ingress is removed only when it is annotated with the domain's ID, or is unannotated with a host rule that matches the domain.
