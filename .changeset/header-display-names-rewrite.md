---
"server": patch
---

The `header-display-names` operator migration rewrites the deprecated `mcp_metadata.header_display_names` column so every label it keeps passes the rules `mcpMetadata.set` applies to header display names. Other labels are replaced with an empty string, so their variables show the default display name. Nothing writes the deprecated column.
