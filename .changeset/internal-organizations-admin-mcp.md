---
"server": patch
---

The staff Admin MCP now says whether an organization is marked internal, in `find_organizations` results and in `get_organization_summary`. `find_organizations` accepts an `internal_status` filter without a search term. Use `internal_status: "internal"` and follow pagination to list all internal organizations, or use `internal_status: "external"` to leave them out of customer analysis.
