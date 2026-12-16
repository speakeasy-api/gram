---
"server": patch
"tunnel": patch
---

Redis clients can use TLS. Setting `GRAM_REDIS_CACHE_CA` (`TUNNEL_REDIS_CA` for the tunnel gateway) to the PEM CA of the instance makes its clients connect with TLS 1.2 or newer and accept only a server certificate that chains to that CA; `GRAM_REDIS_NEXT_CA` does the same for the instance switch's next instance, so the switch can move between a plaintext and a TLS instance. The names in the server certificate are not checked, since clients connect by IP address and the CA is issued per instance. A CA that is set but empty or unreadable fails startup. Pooled TLS connections through the switch are reused instead of being redialled. With no CA set, clients connect exactly as before.
