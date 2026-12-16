---
"server": patch
---

Suspected connection problems no longer list a person whose saved sign-in to a service expired: a renewal the service refused with invalid_grant, and the failures that only follow from it until the person next signs in. A failed new sign-in, or a failure after one, still counts. Connection logs now record when a request or an app's renewal failed because the service refused to renew the person's sign-in, and which connection it was. Sign-in attempts are read for 7 days, so a failed one older than that no longer ends the exclusion.
