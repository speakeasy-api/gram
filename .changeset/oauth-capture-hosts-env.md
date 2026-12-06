---
"server": minor
---

Add `GRAM_OAUTH_CAPTURE_HOSTS`, a comma-separated list of hostnames to refuse, with their subdomains, as OAuth redirect URI, Client ID Metadata Document URL and `jwks_uri` hosts. It adds to the built-in list of public request-capture services and cannot remove from it, so a newly abused echo or capture service can be blocked without a code change. Every `gram` command, including the `help` and `version` commands, reads it at startup and refuses to start if an entry is not a plain lowercase hostname. Only the top-level `gram --help` flag runs without reading it.
