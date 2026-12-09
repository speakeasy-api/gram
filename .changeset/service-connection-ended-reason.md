---
"server": patch
---

Speakeasy now records why and when a service connection stopped working: the provider refused to renew it, the provider rejected the app registration, the person disconnected it, an admin revoked it, its registration was deleted or changed, its session limit was reached, the sign-in it was made through ended, or that sign-in's issuer was deleted. The first reason recorded is kept, and connecting again clears it. Temporary provider failures record nothing. Nothing reads the reason yet, and no connection behaves differently.
