---
"server": minor
---

`workloadIdentities.withdrawIssuer` accepts `check_expected_rules` and `expected_rules`. With the check on, the withdrawal is refused with a conflict unless the issuer's active access rules, and the agents assigned to them, are exactly those listed, so a caller never removes rules it did not review. An empty list then means the caller expects none.
