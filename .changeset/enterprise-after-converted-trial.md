---
"server": patch
"admin": patch
---

Staff can move an organization to enterprise in the admin app when its enterprise trial already converted to another tier, such as pay-as-you-go through checkout. Before, the account type change was refused and the trial could not be converted again, so there was no route to enterprise. The move also re-enables a chat key that was disabled because the pay-as-you-go subscription lapsed. An unconverted trial still goes through Mark as converted, and an organization already on enterprise is told so.

When the organization has a linked Stripe subscription, the move opens a dialog that says what happens to billing, then changes the account type and sets the subscription to cancel at the end of its billing period, showing each step. When that subscription ends, its link is cleared and the organization stays on enterprise. A Stripe Checkout success for a contracted enterprise organization is now ignored with a warning in the logs, where before it moved the organization to pay-as-you-go. A contracted enterprise organization can no longer start self-serve Checkout.
