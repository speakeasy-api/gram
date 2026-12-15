---
"server": patch
---

Custom-domain cleanup now removes ingresses left by an interrupted setup when an unverified domain is deleted, and only removes ingresses labelled with that domain's ID. When an organization verifies a hostname, a competing unverified claim with saved Kubernetes names is deleted and its ingresses are removed before the verified domain is set up. A deleted domain keeps its Kubernetes names until the next owner's setup takes over its ingresses, so cleanup still runs if that owner is removed first. Older verification workflows no longer recreate a domain that its organization deleted. Retrying a staff delete of an already deleted domain redispatches its cleanup.
