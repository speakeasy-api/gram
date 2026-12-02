---
"server": patch
---

Plugin reads no longer fail for the whole project when one plugin server has no usable address; that server comes back with an `address_issue` code, and publishing or downloading a package now refuses it with a 412 that names the server, plugin and reason instead of a 500.
