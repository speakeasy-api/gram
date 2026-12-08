---
"server": patch
---

An API request that sends no credential to a route that requires one now gets the same 401 whatever its body, instead of a 400 that describes the route's payload. The check runs before the body is read. A body whose declared size is over the request limit still gets a 413.
