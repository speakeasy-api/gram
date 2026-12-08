---
"server": patch
---

Custom domain certificate health is now read from the cert-manager Certificate status (validity window, requested hostnames and readiness) instead of from the stored TLS certificate, and certificate expiry is still checked against the server's own clock. The reported issues and expiry date are unchanged, except that a stored certificate that cannot be decoded is now reported as missing rather than invalid. Applying a custom domain now refuses a stored TLS Secret name other than the one derived for the domain, and no longer inspects the Secret itself. Deleting a custom domain removes its routes, leaves the TLS Secret to Kubernetes garbage collection through its cert-manager Certificate and logs the Secret's name.
