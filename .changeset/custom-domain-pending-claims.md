---
"server": patch
---

Unverified custom-domain claims expire when DNS verification times out, without modifying Kubernetes resources. Claims pinned by an active network ingress, or with saved Kubernetes ingress or TLS secret names, are not removed automatically. Hostname lookups for routing and ownership checks consider only verified claims. Staff can delete custom domains through the admin API and Staff Admin MCP with audit logging.
