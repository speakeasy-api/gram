package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
)

var AdminConnectionProblemServer = Type("AdminConnectionProblemServer", func() {
	Description("The one live MCP server a problem is on.")
	Required("id", "name")

	Attribute("id", String, "The mcp_servers row ID.")
	Attribute("name", String, "Display name of the server.")
})

var AdminConnectionProblemSignInProvider = Type("AdminConnectionProblemSignInProvider", func() {
	Description("The global sign-in provider (remote_session_issuers row with no project or organization) every failing server signs in to.")
	Required("id", "slug")

	Attribute("id", String, "The remote_session_issuers row ID.")
	Attribute("slug", String, "The issuer slug.")
})

var AdminEnterpriseConnectionProblem = Type("AdminEnterpriseConnectionProblem", func() {
	Description("One suspected MCP connection problem, as the organization's dashboard lists it now. People are counted, never named.")
	Required("key", "organization_id", "organization_name", "organization_slug", "project_id", "project_name", "project_slug", "opens_in_overview", "headline", "who_fixes", "people_count", "since", "since_at_least", "last_failed_at")

	Attribute("key", String, "The problem key staff alerting logs. Every one-person problem has the key one_person.")
	Attribute("organization_id", String, "The organization ID.")
	Attribute("organization_name", String, "The organization name.")
	Attribute("organization_slug", String, "The organization slug.")
	Attribute("project_id", String, "The project ID.")
	Attribute("project_name", String, "The project name.")
	Attribute("project_slug", String, "The project slug.")
	Attribute("server", AdminConnectionProblemServer, "The MCP server, when every failure is on one live server.")
	Attribute("opens_in_overview", Boolean, "True when the project's Overview can open the problem from its key, because it places the problem under one MCP sign-in. Always false for a one-person problem.")
	Attribute("sign_in_provider", AdminConnectionProblemSignInProvider, "The global sign-in provider, when the problem is signing in to the service and every failing server signs in to the same global provider, chosen as serving chooses it: from the server's client associations when its organization takes it from them, else from the server's own setting.")
	Attribute("headline", String, "What is wrong, in the words the dashboard uses.")
	Attribute("who_fixes", String, "Who has to act.", func() {
		Enum("person", "admin", "provider", "app", "speakeasy", "unknown")
	})
	Attribute("people_count", Int64, "How many people are failing.")
	Attribute("since", String, "When the problem started.", func() { Format(FormatDateTime) })
	Attribute("since_at_least", Boolean, "True when the start is not recorded, so the problem may have started before since.")
	Attribute("last_failed_at", String, "The latest failure.", func() { Format(FormatDateTime) })
})

var AdminEnterpriseConnectionProblems = Type("AdminEnterpriseConnectionProblems", func() {
	Description("The suspected MCP connection problems listed now in enterprise organizations, newest first. A read that runs out of time returns what it read.")
	Required("as_of", "problems", "problems_not_shown", "projects_read", "projects_not_read", "cut_short")

	Attribute("as_of", String, "When the list was read.", func() { Format(FormatDateTime) })
	Attribute("problems", ArrayOf(AdminEnterpriseConnectionProblem), "The problems, newest first.")
	Attribute("problems_not_shown", Int64, "Problems found past the most the list holds.")
	Attribute("projects_read", Int64, "Enterprise projects with a recent failed connection whose problems were read.")
	Attribute("projects_not_read", Int64, "Enterprise projects with a recent failed connection that were not checked: out of time, past the most a read covers, or a failed read.")
	Attribute("cut_short", Boolean, "True when the list may be missing problems: projects were not read, too many projects had failures to check, or problems were not shown.")
})

// MCP parity: exposed through Staff Admin MCP as list_enterprise_connection_problems.
// Deliberately not a Platform MCP tool: it reads across organizations.
func connectionProblemMethods() {
	Method("listEnterpriseConnectionProblems", func() {
		Meta("openapi:operationId", "adminListEnterpriseConnectionProblems")
		Meta("openapi:extension:x-speakeasy-name-override", "listEnterpriseConnectionProblems")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminListEnterpriseConnectionProblems"}`)
		Description("The suspected MCP connection problems listed now in every enterprise organization, read when asked. A read past its deadline returns the problems it read and says how many projects it could not read.")
		Payload(func() {
			security.AdminAuthPayload()
		})
		Result(AdminEnterpriseConnectionProblems)
		HTTP(func() {
			GET("/admin/connectionProblems.listEnterprise")
			Response(StatusOK)
		})
	})
}
