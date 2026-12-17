---
"admin": patch
"dashboard": patch
"server": patch
---

Remove the Tailscale OAuth migration admin page and what was left of the retired Tailscale Kubernetes operator ingress. Every private network ingress runs on the tailnet gateway, so the network ingress `runtime` field now only reports `gateway`. Tailscale OAuth clients are now always sealed under the organization's own key: an organization's first private network connection creates its key, and the shared platform key is never used for them.
