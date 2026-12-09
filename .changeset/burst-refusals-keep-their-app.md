---
"server": patch
---

Repeated connection refusals from different apps, clients or networks are now counted on separate rows, so denied clients show attempts under the right app and count the networks they came from. For refusals that otherwise match, once the limit of clients and networks is reached, further attempts still count but add no network. Rows already stored keep their old attribution until they age out after 30 days.
