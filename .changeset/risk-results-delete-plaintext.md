---
"server": patch
"admin": patch
---

Risk findings in Postgres no longer store their matched text. Shadow MCP blocks and skill prompt-injection scans stop writing it, shadow MCP finding descriptions no longer include the server's URL or command, and a new cleanup on the admin dashboard's Secret backfills page deletes the text already stored. Exact and regex exclusions now apply only to ClickHouse findings. The Postgres to ClickHouse findings migration command and the Postgres mode of the preset sweep are removed, since both needed the matched text.
