---
"server": patch
---

Certificates for custom domains now get a new private key each time they renew. Before, a renewed certificate kept the private key of the certificate it replaced. Existing custom domains pick this up the next time their routing is updated.
