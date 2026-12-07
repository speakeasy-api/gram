---
"server": minor
---

The staff Admin MCP server can now read the AI client catalog and the CIMD client review queue, with the same rules as the admin dashboard. `list_ai_catalog_products` and `get_ai_catalog_product` list products and show one product with its documents and how many organizations block it. `list_cimd_client_candidates` and `get_cimd_client_candidate` list the review queue by status (pending by default) with each client's reach, and show one candidate with its decision and the issuers that saw it. The tools are read-only and need a live staff session.
