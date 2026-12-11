---
"server": patch
---

Enforce expression byte size caps, comprehension nesting limits, runtime cost budgets, and evaluation deadlines on CEL predicates for webhook trigger filters, risk rules and detection scopes, spend rules, and sensor match expressions, and authenticate incoming trigger webhooks before decoding configuration or compiling filters. Spend rule target values are limited to 1,024 bytes, and a stored spend rule expression that fails to compile or evaluate is enforced fail-closed.
