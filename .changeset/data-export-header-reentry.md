---
"server": patch
"dashboard": patch
---

Updating an OTEL data export destination preserves omitted stored header values only when the submitted `endpoint_url` is byte-for-byte identical to the stored value after trimming surrounding whitespace. Any other `endpoint_url` difference (including case, default port, or a trailing slash) requires supplying every header value explicitly.

OTEL data export relays and route test requests do not follow HTTP redirects, return 3xx responses directly, and skip delivery for disabled organizations and deleted projects. Data export mutations require an enforced `org:admin` grant. The dashboard destination editor clears stored header value placeholders and requires re-entry when the trimmed endpoint URL differs from the stored value.
