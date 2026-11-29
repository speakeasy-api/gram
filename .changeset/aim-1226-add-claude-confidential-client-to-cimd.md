---
"server": patch
---

Claude's confidential client joins the CIMD known-client catalog as "Anthropic (Claude enterprise sign-in)". Presets-mode issuers now admit its client_id (`https://claude.ai/oauth/mcp-oauth-client-metadata/confidential_client`), which Claude uses with `private_key_jwt` client authentication for enterprise-managed authorization (ID-JAG) token requests.
