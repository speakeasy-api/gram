package admin

import (
	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

var AdminPluginRepositoryMigration = Type("AdminPluginRepositoryMigration", func() {
	Attribute("project_id", String, "Project ID.", func() { Format(FormatUUID) })
	Attribute("organization_id", String, "Organization that owns the project.")
	Attribute("project_name", String, "Project display name.")
	Attribute("project_slug", String, "Project slug.")
	Attribute("repo_owner", String, "Stored GitHub repository owner.")
	Attribute("repo_name", String, "Stored GitHub repository name.")
	Attribute("bound", Boolean, "Whether the project has a trusted repository ID binding.")
	Attribute("repository_id", String, "The bound GitHub repository ID as a decimal string. Absent when the project is unbound.", func() { Pattern(`^[0-9]+$`) })
	Required("project_id", "organization_id", "project_name", "project_slug", "repo_owner", "repo_name", "bound")
})

var AdminPluginRepositoryMigrationList = Type("AdminPluginRepositoryMigrationList", func() {
	Attribute("items", ArrayOf(AdminPluginRepositoryMigration), "Projects with a plugin repository, ordered by project ID.")
	Attribute("next_cursor", String, "Pass as after for the next page; absent on the last page.", func() { Format(FormatUUID) })
	Required("items")
})

var AdminPluginRepositoryMigrationEntry = Type("AdminPluginRepositoryMigrationEntry", func() {
	Attribute("project_id", String, "Project ID.", func() { Format(FormatUUID) })
	Attribute("repository_id", String, "The historically verified GitHub repository ID as a decimal string.", func() { Pattern(`^[0-9]+$`) })
	Attribute("evidence", String, "Reference to trusted historical evidence that identifies this repository for the project.", func() { Pattern(`\S`) })
	Attribute("replace_repository_id", String, "Expected currently bound repository ID when verifying a rename or GitHub App reinstallation of the same repository. Different-ID replacement requires the separate reprovision operation. Omit to bind an unbound project.", func() { Pattern(`^[0-9]+$`) })
	Attribute("repository_name", String, "Current name of the same repository to verify, under the configured owner. Only allowed with replace_repository_id; defaults to the recorded name. This cannot adopt a different repository.", func() {
		Pattern(`^[A-Za-z0-9._-]+$`)
		MaxLength(100)
	})
	Required("project_id", "repository_id", "evidence")
})

var AdminPluginRepositoryMigrationOutcome = Type("AdminPluginRepositoryMigrationOutcome", func() {
	Attribute("project_id", String, "Project ID.", func() { Format(FormatUUID) })
	Attribute("status", String, "Outcome of verifying or applying the binding.", func() {
		Enum("verified", "bound", "already_bound", "conflict", "precondition_failed", "unavailable", "failed")
	})
	Attribute("message", String, "Details of the outcome.")
	Required("project_id", "status", "message")
})

var AdminPluginRepositoryMigrationApplyResult = Type("AdminPluginRepositoryMigrationApplyResult", func() {
	Attribute("items", ArrayOf(AdminPluginRepositoryMigrationOutcome), "Outcome for each entry, in request order.")
	Required("items")
})

var AdminPluginRepositoryReprovisionResult = Type("AdminPluginRepositoryReprovisionResult", func() {
	Attribute("status", String, "Reprovisioning outcome.")
	Attribute("message", String, "Details of the outcome.")
	Required("status", "message")
})

func pluginRepositoryMigrationMethods() {
	Method("listPluginRepositoryMigrations", func() {
		Description("Lists plugin repositories across organizations for verified staff and reports whether each is bound to a trusted GitHub repository ID.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("after", String, "Continue after this project ID.", func() { Format(FormatUUID) })
			Attribute("search", String, "Case-insensitive substring of the repository, project ID, name, or slug. Returns up to eight matches per page.", func() {
				MinLength(2)
				MaxLength(128)
			})
			Attribute("project_id", String, "Look up the inventory row for exactly this project ID.", func() { Format(FormatUUID) })
		})
		Result(AdminPluginRepositoryMigrationList)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/plugin-repository-migrations")
			Param("after")
			Param("search")
			Param("project_id")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminListPluginRepositoryMigrations")
		Meta("openapi:extension:x-speakeasy-name-override", "listPluginRepositoryMigrations")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminListPluginRepositoryMigrations"}`)
	})

	Method("applyPluginRepositoryMigrations", func() {
		Description("Verifies repository bindings and, unless dry_run is true, records them for the specified projects. Attestation can backfill an unbound project or update the location of the same repository. A different repository cannot inherit the marketplace URL through attestation; use the separate reprovision operation to create a new private replacement.")
		Payload(func() {
			security.AdminAuthPayload()
			Meta("openapi:typename", "ApplyPluginRepositoryMigrationsRequestBody")
			Attribute("entries", ArrayOf(AdminPluginRepositoryMigrationEntry), "Repository bindings to verify or apply.", func() { MinLength(1); MaxLength(50) })
			Attribute("dry_run", Boolean, "Verify bindings without recording them.")
			Required("entries", "dry_run")
		})
		Result(AdminPluginRepositoryMigrationApplyResult)
		declareUnavailable()
		HTTP(func() {
			POST("/admin/plugin-repository-migrations/apply")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminApplyPluginRepositoryMigrations")
		Meta("openapi:extension:x-speakeasy-name-override", "applyPluginRepositoryMigrations")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminApplyPluginRepositoryMigrations"}`)
	})

	Method("reprovisionPluginRepository", func() {
		Description("Provisions a new private repository for one project as a separate recovery operation. Without replace_repository_id the project must be unbound; with it, the current binding is retired and replaced. Existing repositories cannot be adopted as replacements through attestation. Requires the organization to be cleared for the current hooks version.")
		Payload(func() {
			security.AdminAuthPayload()
			Meta("openapi:typename", "ReprovisionPluginRepositoryRequestBody")
			Attribute("project_id", String, "Project ID.", func() { Format(FormatUUID) })
			Attribute("reason", String, "Staff reason for reprovisioning.", func() { Pattern(`\S`) })
			Attribute("replace_repository_id", String, "Retire the current binding and replace it. Set to the repository ID the project is currently bound to; the request is refused unless it matches.", func() { Pattern(`^[0-9]+$`) })
			Required("project_id", "reason")
		})
		Result(AdminPluginRepositoryReprovisionResult)
		declareUnavailable()
		Error(string(oops.CodeFailedPrecondition), func() { Description(oops.CodeFailedPrecondition.UserMessage()) })
		HTTP(func() {
			POST("/admin/plugin-repository-migrations/reprovision")
			Response(StatusOK)
			declareUnavailableResponse()
			Response(string(oops.CodeFailedPrecondition), StatusPreconditionFailed, func() { ContentType("application/json") })
		})
		Meta("openapi:operationId", "adminReprovisionPluginRepository")
		Meta("openapi:extension:x-speakeasy-name-override", "reprovisionPluginRepository")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminReprovisionPluginRepository"}`)
	})
}
