---
"server": patch
---

OpenRouter usage is now read from the usage ledger, which meters every platform-billed generation whichever credential sent it: the dashboard credit meter, spend caps, the admin key usage view (rounded to cents) and credit-threshold alerts all use it, and the credits poll no longer decrypts organization keys. Invoice spend comes from the ledger too. For an organization's own key it switches only from the ledger's first complete day, so earlier spend reported by OpenRouter is kept, with the organization's federated usage on those days added to it.
