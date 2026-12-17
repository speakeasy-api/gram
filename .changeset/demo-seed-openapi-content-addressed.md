---
"server": patch
---

The demo seed now stores the demo organization's OpenAPI document under a path that includes its sha256. Blob writes are meant for content-addressed paths, and the GCS store only creates objects, keeping an existing one without an error, so on GCS a changed document used to leave the old bytes in the bucket while the assets row recorded the new document's hash and length.
