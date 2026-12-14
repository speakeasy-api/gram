---
"server": minor
"admin": minor
---

Staff can see the suspected MCP connection problems open now in every enterprise organization, on a new Connection problems page in the admin site and through the list_enterprise_connection_problems Admin MCP tool. Each row names the organization, project and, when the problem is on one server, the MCP server, with the dashboard's wording, who fixes it, how many people and since when. People are counted, never named. The list is read when asked, using the same project read as the hourly alerting job, and returns what it read within 30 seconds, saying how many projects it could not read.

Concurrent requests share one read. The hourly alerting job now counts a project whose read was cut off by the job ending as left out rather than failed, and its per-project warning reads "read suspected problems of a project".

Each row links to what helps with that problem: "Open problem in dashboard" starts a support session on the project's Overview with the problem open. Problems the Overview cannot place under one MCP sign-in, and one-person problems, get "Open project overview" instead. "Server logs" opens Datadog filtered to the server's id for problems Speakeasy fixes. "Sign-in provider" opens the global sign-in provider's page when every failure goes through that one provider, chosen as serving chooses it. Opening an organization's dashboard from the admin site can now name one of its live projects, and a suspected problem key on it; the server checks both and builds the destination itself. The Admin MCP tool returns the newest 100 problems and counts the rest, and says which ones the Overview can open.
