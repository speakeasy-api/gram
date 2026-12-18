package admin

import (
	"fmt"

	. "goa.design/goa/v3/dsl"

	"github.com/speakeasy-api/gram/server/design/auditlogs"
	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	"github.com/speakeasy-api/gram/server/design/usage"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

var MarkEnterpriseTrialConvertedResult = Type("MarkEnterpriseTrialConvertedResult", func() {
	Description("Privacy-minimal result of recording an enterprise trial conversion.")
	Required("organization_id", "converted_at")

	Attribute("organization_id", String, "The converted organization ID.")
	Attribute("converted_at", String, func() {
		Description("The time at which the enterprise trial was recorded as converted.")
		Format(FormatDateTime)
	})
})

var AdminUserOrganization = Type("AdminUserOrganization", func() {
	Required("id", "name", "slug")
	Attribute("id", String)
	Attribute("name", String)
	Attribute("slug", String)
	Attribute("disabled_at", String, func() { Format(FormatDateTime) })
})
var AdminUser = Type("AdminUser", func() {
	Required("id", "display_name", "email", "organizations", "organization_count")
	Attribute("id", String)
	Attribute("display_name", String)
	Attribute("email", String)
	Attribute("last_login", String, func() { Format(FormatDateTime) })
	Attribute("organizations", ArrayOf(AdminUserOrganization))
	Attribute("organization_count", Int64)
})
var AdminListUsersResult = Type("AdminListUsersResult", func() {
	Required("users", "total", "page", "limit")
	Attribute("users", ArrayOf(AdminUser))
	Attribute("total", Int64)
	Attribute("page", Int)
	Attribute("limit", Int)
})
var AdminListUserOrganizationsResult = Type("AdminListUserOrganizationsResult", func() {
	Required("organizations", "total", "page", "limit")
	Attribute("organizations", ArrayOf(AdminUserOrganization))
	Attribute("total", Int64)
	Attribute("page", Int)
	Attribute("limit", Int)
})

var AdminTrialCardSharingOrganization = Type("AdminTrialCardSharingOrganization", func() {
	Description("Another organization that offered the same card to start its self-serve trial. Carries no card or Stripe identifiers.")
	Required("id", "name", "slug", "card_added_at")

	Attribute("id", String, "The ID of the other organization.")
	Attribute("name", String, "The name of the other organization.")
	Attribute("slug", String, "The slug of the other organization.")
	Attribute("card_added_at", String, func() {
		Description("The time at which the other organization last offered a card to start its trial.")
		Format(FormatDateTime)
	})
	Attribute("rejection_reason", String, func() {
		Description("Why the card could not start the other organization's trial. Absent when the card started that organization's trial.")
		Enum("prepaid_card", "card_used")
	})
})

var AdminOrganization = Type("AdminOrganization", func() {
	Description("Organization details surfaced to admin operators.")
	Required("id", "name", "slug", "account_type", "whitelisted", "member_count", "created_at", "updated_at")

	Attribute("id", String, "The ID of the organization")
	Attribute("name", String, "The name of the organization")
	Attribute("slug", String, "The slug of the organization")
	Attribute("account_type", String, "Speakeasy account type (e.g. free, pro, payg, enterprise).")
	Attribute("workos_id", String, "WorkOS organization ID, if linked.")
	Attribute("workos_dashboard_url", String, func() {
		Description("Link to the organization in the WorkOS dashboard. Absent when the organization is not linked to WorkOS or the deployment has no WorkOS environment configured.")
		Format(FormatURI)
	})
	Attribute("stripe_customer_id", String, "Stripe customer ID, if billing metadata has a customer.")
	Attribute("stripe_subscription_id", String, "Current Stripe subscription ID, if subscribed.")
	Attribute("stripe_customer_dashboard_url", String, func() {
		Description("Link to the Stripe customer in the Stripe dashboard. Absent when the organization has no Stripe customer or the deployment has no Stripe API key configured.")
		Format(FormatURI)
	})
	Attribute("stripe_subscription_dashboard_url", String, func() {
		Description("Link to the Stripe subscription in the Stripe dashboard. Absent when the organization has no Stripe subscription or the deployment has no Stripe API key configured.")
		Format(FormatURI)
	})
	Attribute("whitelisted", Boolean, "Whether the organization is whitelisted for full access.")
	// Defaulted rather than required. The admin dashboard ships separately from
	// the server and validates responses, so a required field would make it
	// reject every organization a not-yet-upgraded server returns.
	Attribute("internal", Boolean, "Whether staff have marked this organization as internal: owned by Speakeasy employees for testing or dogfooding. A label for analytics; it grants nothing.", func() { Default(false) })
	Attribute("non_marketing_email_suppressed_at", String, "Manual suppression of routine nonmarketing email, independent of trial status.", func() { Format(FormatDateTime) })
	Attribute("non_marketing_email_automatically_suppressed", Boolean, "Whether an unconverted demoted trial suppresses routine nonmarketing email.")
	Attribute("disabled_at", String, func() {
		Description("The time at which the organization was disabled, if any.")
		Format(FormatDateTime)
	})
	Attribute("trial_state", String, func() {
		Description("Lifecycle state of the organization's enterprise trial.")
		Enum("none", "running", "ending_soon", "expired", "demoted", "converted")
	})
	Attribute("trial_tier", String, "The trial tier. Absent when the organization never trialled.")
	Attribute("trial_ends_at", String, func() {
		Description("The time at which the enterprise trial ends. Absent when the organization never trialled.")
		Format(FormatDateTime)
	})
	Attribute("trial_converted_at", String, func() {
		Description("The time at which the trial converted to a paid plan, if any.")
		Format(FormatDateTime)
	})
	Attribute("trial_demoted_at", String, func() {
		Description("The time at which the organization was demoted after its trial, if any.")
		Format(FormatDateTime)
	})
	Attribute("trial_card_added_at", String, func() {
		Description("The time at which the organization last offered a card to start its self-serve trial. Absent when it never offered one, and absent on list rows.")
		Format(FormatDateTime)
	})
	Attribute("trial_card_rejection_reason", String, func() {
		Description("Why the organization's latest card could not start its self-serve trial. Absent when that card started the trial or no card was offered, and absent on list rows.")
		Enum("prepaid_card", "card_used")
	})
	Attribute("organizations_sharing_trial_card", ArrayOf(AdminTrialCardSharingOrganization), "Other organizations that offered the same card as this organization's latest card, oldest first, with whether it started their trial. Absent when none did or no card was offered, and absent on list rows.")
	Attribute("adoption_dashboard_url", String, func() {
		Description("Staff-entered link to the organization's adoption dashboard. Absent when none has been set.")
		Format(FormatURI)
	})
	Attribute("member_count", Int, "Number of active members in the organization.")
	// Deliberately not an Enum. The value is whatever the creating flow
	// recorded, so a new flow added on the server would otherwise fail response
	// validation until this list caught up. Absent means no flow recorded one.
	Attribute("creation_source", String, "The flow that created the organization (e.g. signup, assistants, platform_admin). Absent when nothing recorded one. Informational only.")
	Attribute("created_at", String, func() {
		Description("The creation date of the organization.")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("The last update date of the organization.")
		Format(FormatDateTime)
	})
})

var AdminProject = Type("AdminProject", func() {
	Description("Project summary surfaced to admin operators.")
	Required("id", "name", "slug", "mcp_server_count", "created_at", "updated_at")

	Attribute("id", String, "The ID of the project")
	Attribute("name", String, "The name of the project")
	Attribute("slug", String, "The slug of the project")
	Attribute("mcp_server_count", Int, "Number of MCP servers in the project, counting both toolset-backed servers and mcp_servers rows.")
	Attribute("created_at", String, func() {
		Description("The creation date of the project.")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("The last update date of the project.")
		Format(FormatDateTime)
	})
})

var AdminProjectDetail = Type("AdminProjectDetail", func() {
	Description("Full project detail surfaced to admin operators, including aggregated counts of child resources.")
	Required(
		"id",
		"name",
		"slug",
		"organization_id",
		"toolset_count",
		"deployment_count",
		"http_tool_count",
		"environment_count",
		"api_key_count",
		"assistant_count",
		"created_at",
		"updated_at",
	)

	Attribute("id", String, "Project ID.")
	Attribute("name", String, "Project name.")
	Attribute("slug", String, "Project slug.")
	Attribute("organization_id", String, "Owning organization ID.")
	Attribute("logo_asset_id", String, "Project logo asset ID, if set.")
	Attribute("functions_runner_version", String, "Functions runner version pin, if set.")
	Attribute("toolset_count", Int, "Number of active toolsets in the project.")
	Attribute("deployment_count", Int, "Total number of deployments in the project.")
	Attribute("active_deployment_id", String, "The deployment the project currently serves. Absent when no deployment has completed.")
	Attribute("http_tool_count", Int, "Number of active HTTP tool definitions in the project.")
	Attribute("environment_count", Int, "Number of active environments in the project.")
	Attribute("api_key_count", Int, "Number of active API keys in the project.")
	Attribute("assistant_count", Int, "Number of active assistants in the project.")
	Attribute("created_at", String, func() { Format(FormatDateTime) })
	Attribute("updated_at", String, func() { Format(FormatDateTime) })
})

var AdminOrganizationMember = Type("AdminOrganizationMember", func() {
	Description("Organization member surfaced to admin operators.")
	Required("id", "email", "display_name", "created_at", "updated_at")

	Attribute("id", String, "User ID.")
	Attribute("email", String, "User email address.")
	Attribute("display_name", String, "User display name.")
	Attribute("last_login", String, func() {
		Description("The time the user last logged in, if any.")
		Format(FormatDateTime)
	})
	Attribute("created_at", String, func() { Format(FormatDateTime) })
	Attribute("updated_at", String, func() { Format(FormatDateTime) })
})

var AdminListOrganizationMembersResult = Type("AdminListOrganizationMembersResult", func() {
	Required("members", "truncated")

	Attribute("members", ArrayOf(AdminOrganizationMember), "The members of the organization, ordered by email, at most 200.")
	Attribute("truncated", Boolean, "True when the organization has more members than were returned.")
})

var AdminListOrganizationProjectsResult = Type("AdminListOrganizationProjectsResult", func() {
	Required("projects")

	Attribute("projects", ArrayOf(AdminProject), "The projects belonging to the organization.")
})

var AdminMcpServer = Type("AdminMcpServer", func() {
	Description("MCP server surfaced to admin operators. Covers both server models: mcp_servers rows and mcp_enabled toolsets that no mcp_servers row points at.")
	Required("id", "name", "visibility", "source", "created_at")

	Attribute("id", String, "The mcp_servers row ID, or the toolset ID for a toolset-only server.")
	Attribute("name", String, "Display name of the server.")
	Attribute("url", String, "The URL clients connect to. Omitted when the server has no routable address.")
	Attribute("upstream_url", String, "The URL of a remote MCP server. Omitted for other server types.")
	Attribute("visibility", String, "The visibility of the server.", func() {
		Enum("disabled", "private", "public")
	})
	Attribute("source", String, "What backs the server. toolset_only is a toolset with no mcp_servers row.", func() {
		Enum("toolset", "remote", "tunneled", "unproxied", "toolset_only")
	})
	Attribute("created_at", String, func() { Format(FormatDateTime) })
})

var AdminListProjectMcpServersResult = Type("AdminListProjectMcpServersResult", func() {
	Required("mcp_servers")

	Attribute("mcp_servers", ArrayOf(AdminMcpServer), "The project's MCP servers, oldest first.")
})

var AdminListOrganizationsResult = Type("AdminListOrganizationsResult", func() {
	Required("organizations", "total")

	Attribute("organizations", ArrayOf(AdminOrganization), "The page of organizations.")
	Attribute("next_cursor", String, "Cursor for the next page; empty when exhausted. Omitted in offset mode.")
	Attribute("total", Int64, "Number of organizations matching the filters, before paging.")
})

var AdminAuditLog = Type("AdminAuditLog", func() {
	Extend(auditlogs.AuditLog)
	Attribute("is_internal", Boolean, "Internal staff-only audit activity; persisted but never published to the outbox. Always present in responses; optional in the schema so clients built against it still read responses from servers that predate it.")
})

var AdminListOrganizationActivityResult = Type("AdminListOrganizationActivityResult", func() {
	Required("logs")

	Attribute("logs", ArrayOf(AdminAuditLog), "List of organization activity.")
	Attribute("next_cursor", String, "Cursor for the next page of results.")
})

var AdminOrganizationStats = Type("AdminOrganizationStats", func() {
	Description("Platform-wide organization counts surfaced above the admin organizations list.")
	Required("total", "created_last_7_days", "customers", "customers_created_last_7_days", "trials_ending_soon", "disabled", "disabled_last_7_days")

	Attribute("total", Int64, "Every organization on the platform, disabled ones included.")
	Attribute("created_last_7_days", Int64, "Organizations created in the last 7 days, whatever their current status.")
	Attribute("customers", Int64, "Organizations on a paid account type (payg or enterprise), disabled ones included.")
	Attribute("customers_created_last_7_days", Int64, "Customers created in the last 7 days, whatever their current status.")
	Attribute("trials_ending_soon", Int64, "Organizations whose trial_state is ending_soon.")
	Attribute("disabled", Int64, "Organizations with disabled_at set.")
	Attribute("disabled_last_7_days", Int64, "Organizations disabled in the last 7 days.")
})

var AdminBulkUpdateAccountTypeResult = Type("AdminBulkUpdateAccountTypeResult", func() {
	Description("Outcome of a bulk account type change.")
	Required("updated_ids", "missing_ids")

	Attribute("updated_ids", ArrayOf(String), "IDs of the organizations whose account type was set. Order is unspecified: do not rely on it.")
	Attribute("missing_ids", ArrayOf(String), "IDs from the request that matched no organization, deduplicated and in request order. Nothing was written for these.")
})

var AdminResolvedOrganization = Type("AdminResolvedOrganization", func() {
	Description("An organization matched by an id or slug lookup, with its identity and its current access state.")
	Required("id", "name", "slug", "account_type", "whitelisted")

	Attribute("id", String, "The ID of the organization.")
	Attribute("name", String, "The name of the organization.")
	Attribute("slug", String, "The slug of the organization.")
	Attribute("account_type", String, "Speakeasy account type (free, pro, payg, or enterprise).")
	Attribute("whitelisted", Boolean, "Whether the organization is currently whitelisted.")
	Attribute("disabled_at", String, func() {
		Description("When the organization was disabled. Absent while it is active.")
		Format(FormatDateTime)
	})
})

var AdminResolveOrganizationsResult = Type("AdminResolveOrganizationsResult", func() {
	Description("Organizations matched by a list of ids and slugs, and the identifiers that matched none.")
	Required("organizations", "missing_ids", "missing_slugs")

	Attribute("organizations", ArrayOf(AdminResolvedOrganization), "Organizations matched, each listed once, in request order (ids first, then slugs).")
	Attribute("missing_ids", ArrayOf(String), "IDs that matched no organization, deduplicated and in request order.")
	Attribute("missing_slugs", ArrayOf(String), "Slugs that matched no organization, deduplicated and in request order.")
})

var AdminBulkDisableOrganizationsResult = Type("AdminBulkDisableOrganizationsResult", func() {
	Description("Outcome of a bulk disable.")
	Required("disabled_ids", "missing_ids")

	Attribute("disabled_ids", ArrayOf(String), "IDs of the organizations that are now disabled and not whitelisted, including any that already were. Order is unspecified.")
	Attribute("missing_ids", ArrayOf(String), "IDs from the request that matched no organization, deduplicated and in request order. Nothing was written for these.")
})

var AdminStripeCustomer = Type("AdminStripeCustomer", func() {
	Description("Stripe customer details shown to an admin before assignment.")
	Required("id", "livemode")
	Attribute("id", String)
	Attribute("name", String)
	Attribute("email", String)
	Attribute("description", String)
	Attribute("livemode", Boolean)
})

var AdminStripeSubscriptionCandidate = Type("AdminStripeSubscriptionCandidate", func() {
	Description("Live Stripe subscription details shown before recording the subscription on a PAYG organization.")
	Required("id", "customer_id", "status")

	Attribute("id", String, "Stripe subscription ID returned by Stripe.")
	Attribute("customer_id", String, "Stripe customer that owns the subscription.")
	Attribute("status", String, "Stripe subscription status.")
})

var AdminStripeSubscription = Type("AdminStripeSubscription", func() {
	Attribute("status", String, func() {
		Enum("incomplete", "incomplete_expired", "trialing", "active", "past_due", "canceled", "unpaid", "paused")
	})
	Attribute("current_period_start", String, func() { Format(FormatDateTime) })
	Attribute("current_period_end", String, func() { Format(FormatDateTime) })
	Attribute("trial_start", String, func() { Format(FormatDateTime) })
	Attribute("trial_end", String, func() { Format(FormatDateTime) })
	Attribute("cancel_at_period_end", Boolean)
	Attribute("cancel_at", String, func() { Format(FormatDateTime) })
	Attribute("canceled_at", String, func() { Format(FormatDateTime) })
	Attribute("payment_failed", Boolean)
	Required("status", "current_period_start", "current_period_end", "cancel_at_period_end", "payment_failed")
})

var AdminInferenceKeyCause = Type("AdminInferenceKeyCause", func() {
	Attribute("cause", String)
	Attribute("description", String)
	Attribute("removable", Boolean)
	Attribute("blocked_reason", String)
	Required("cause", "description", "removable")
})

var AdminInferenceKeyRepairState = Type("AdminInferenceKeyRepairState", func() {
	Description("Committed local key policy, without provider usage or credentials.")
	Attribute("key_type", String)
	Attribute("monthly_credits", Int64)
	Attribute("disabled", Boolean)
	Attribute("disable_causes", ArrayOf(String))
	Attribute("disable_causes_classified", Boolean)
	Attribute("cause_diagnostics", ArrayOf(AdminInferenceKeyCause))
	Required("key_type", "monthly_credits", "disabled", "disable_causes", "disable_causes_classified", "cause_diagnostics")
})

var AdminInferenceKeyRepairResult = Type("AdminInferenceKeyRepairResult", func() {
	Attribute("key", AdminInferenceKeyRepairState)
	Attribute("reconciliation_pending", Boolean)
	Required("key", "reconciliation_pending")
})

var AdminInferenceKey = Type("AdminInferenceKey", func() {
	Description("Current usage and configured state for one materialized platform-managed OpenRouter key, without key material or provider identifiers.")
	Attribute("key_type", String)
	Attribute("credits_used", Float64, "Credits spent this month in USD.")
	Attribute("monthly_credits", Int64)
	Attribute("disabled", Boolean)
	Attribute("disable_causes", ArrayOf(String), "Active internal disable causes. Omitted for legacy unclassified rows.")
	Attribute("cause_diagnostics", ArrayOf(AdminInferenceKeyCause))
	Attribute("disable_causes_classified", Boolean, "Whether disable_causes is classified, including an explicitly empty cause set.")
	Required("key_type", "credits_used", "monthly_credits", "disabled", "disable_causes_classified")
})

var AdminInferenceKeyLimit = Type("AdminInferenceKeyLimit", func() {
	Description("The configured monthly limit for one materialized platform-managed OpenRouter key.")
	Attribute("key_type", String)
	Attribute("monthly_credits", Int64)
	Required("key_type", "monthly_credits")
})

var AdminInferenceSpendMonth = Type("AdminInferenceSpendMonth", func() {
	Attribute("period_start", String, func() { Format(FormatDate) })
	Attribute("period_end", String, "Exclusive end of the UTC calendar month.", func() { Format(FormatDate) })
	Attribute("spend_usd", String)
	Required("period_start", "period_end", "spend_usd")
})

var AdminPaygBillingSummary = Type("AdminPaygBillingSummary", func() {
	Attribute("period_start", String, func() { Format(FormatDateTime) })
	Attribute("period_end", String, func() { Format(FormatDateTime) })
	Attribute("tum_tokens", Int64)
	Attribute("tum_unit_price_usd", String)
	Attribute("tum_cost_usd", String)
	Attribute("other_inference_spend_usd", String)
	Attribute("recorded_through", String, func() { Format(FormatDate) })
	Attribute("estimated_total_usd", String)
	Required("period_start", "period_end", "tum_tokens", "tum_unit_price_usd", "tum_cost_usd", "other_inference_spend_usd", "estimated_total_usd")
})
var AdminMeterUsageBucket = Type("AdminMeterUsageBucket", func() {
	Attribute("from", String, "Inclusive UTC day boundary", func() { Format(FormatDateTime) })
	Attribute("to", String, "Exclusive UTC day boundary", func() { Format(FormatDateTime) })
	Attribute("total", String, "Exact integer ordinary usage quantity as a decimal string")
	Required("from", "to", "total")
})

var AdminMeterUsageResponse = Type("AdminMeterUsageResponse", func() {
	Attribute("family", String, func() {
		Enum("agent_session_storage", "mcp_bandwidth", "risk_content_scans")
	})
	Attribute("window", usage.MeterUsageWindow)
	Attribute("billing_cycles", ArrayOf(usage.MeterUsageWindow), "Trailing twelve billing-cycle date windows")
	Attribute("unit", String, func() { Enum("stokens", "bytes") })
	Attribute("total", String, "Exact integer ordinary usage period total as a decimal string")
	Attribute("buckets", ArrayOf(AdminMeterUsageBucket), "Dense UTC daily ordinary usage buckets")
	Attribute("queried_at", String, "Retrieval timestamp, not an ingestion watermark", func() { Format(FormatDateTime) })
	Attribute("measurement_method", String)
	Required("family", "window", "billing_cycles", "unit", "total", "buckets", "queried_at", "measurement_method")
})

var AdminSpendBreakdownResponse = Type("AdminSpendBreakdownResponse", func() {
	Attribute("window", usage.MeterUsageWindow)
	Attribute("billing_cycles", ArrayOf(usage.MeterUsageWindow), "Trailing twelve billing-cycle date windows")
	Attribute("currency", String, func() { Enum("USD") })
	Attribute("pricing_basis", String, func() { Enum("current_payg_list_price") })
	Attribute("queried_at", String, "Retrieval timestamp used to distinguish current and future buckets", func() { Format(FormatDateTime) })
	Attribute("total_cost_usd", String, "Exact estimated total at current PAYG list prices")
	Attribute("products", ArrayOf(usage.SpendProduct), "The three metered products in stable display order")
	Required("window", "billing_cycles", "currency", "pricing_basis", "queried_at", "total_cost_usd", "products")
})

var AdminCustomerUsageProductCost = Type("AdminCustomerUsageProductCost", func() {
	Attribute("product_id", String, func() { Enum("agent_session_storage", "risk_content_scans", "mcp_egress") })
	Attribute("cost_usd", String, "Exact estimated cost at current PAYG list prices")
	Required("product_id", "cost_usd")
})

var AdminCustomerUsage = Type("AdminCustomerUsage", func() {
	Description("One paying organization's estimated usage at current PAYG list prices.")
	Attribute("organization_id", String)
	Attribute("name", String)
	Attribute("slug", String)
	Attribute("account_type", String, func() { Enum("enterprise", "pro", "payg") })
	Attribute("trial_state", String, func() {
		Enum("none", "running", "ending_soon", "expired", "demoted", "converted")
	})
	Attribute("current_cycle", usage.MeterUsageWindow, "The billing cycle containing queried_at")
	Attribute("window", usage.MeterUsageWindow, "From the first chart bucket's start to the last bucket's end")
	Attribute("products", ArrayOf(usage.SpendProduct), "The three metered products in stable display order. quantity and cost_usd cover the current cycle to date. buckets are the chart buckets for the requested interval: billing cycles for monthly, days or Monday-start weeks of the current cycle otherwise.")
	Attribute("previous_period", usage.MeterUsageWindow, "The start of the previous billing cycle, cut to the same number of elapsed days as the current one. Absent when the organization did not exist before the current cycle.")
	Attribute("previous_period_costs", ArrayOf(AdminCustomerUsageProductCost), "Per-product costs over previous_period. Empty when previous_period is absent.")
	Attribute("error", String, "Why this organization's usage could not be read. products is empty when set.")
	Required("organization_id", "name", "slug", "account_type", "trial_state", "current_cycle", "window", "products", "previous_period_costs")
})

var AdminCustomerUsageResponse = Type("AdminCustomerUsageResponse", func() {
	Attribute("interval", String, func() { Enum("daily", "weekly", "monthly") })
	Attribute("currency", String, func() { Enum("USD") })
	Attribute("pricing_basis", String, func() { Enum("current_payg_list_price") })
	Attribute("queried_at", String, "Retrieval timestamp used to distinguish current and future buckets", func() { Format(FormatDateTime) })
	Attribute("customers", ArrayOf(AdminCustomerUsage), "Every qualifying organization, ordered by name")
	Required("interval", "currency", "pricing_basis", "queried_at", "customers")
})

var AdminSession = Type("AdminSession", func() {
	Attribute("email", String)
	Attribute("name", String)
	Required("email")
})

var AdminChatAnalysisSettings = Type("AdminChatAnalysisSettings", func() {
	Attribute("organization_id", String)
	Attribute("work_units_enabled", Boolean)
	Attribute("work_units_daily_cap", Int)
	Attribute("business_memory_enabled", Boolean)
	Attribute("business_memory_daily_cap", Int)
	Attribute("is_default", Boolean)
	Required("organization_id", "work_units_enabled", "work_units_daily_cap", "business_memory_enabled", "business_memory_daily_cap", "is_default")
})

var AdminChatAnalysisTriggerResult = Type("AdminChatAnalysisTriggerResult", func() {
	Attribute("projects_signaled", Int)
	Required("projects_signaled")
})

var AdminDashboardRedirect = Type("AdminDashboardRedirect", func() {
	Attribute("location", String)
	Attribute("cache_control", String)
	Required("location", "cache_control")
})

// Shared so the two write paths, and the service's own copy of the check,
// cannot drift into accepting different sets.
var accountTypes = conv.AnySlice(constants.AccountTypes)

func declareUnavailable() {
	Error(string(oops.CodeUnavailable), func() {
		Description(oops.CodeUnavailable.UserMessage())
		Fault()
	})
}

func declareUnavailableResponse() {
	Response(string(oops.CodeUnavailable), StatusServiceUnavailable, func() { ContentType("application/json") })
}

var _ = Service("admin", func() {
	Description("Operations supporting admin tasks, protected by Google workspace auth.")
	Security(security.AdminAuth)
	shared.DeclareErrorResponses()

	Method("login", func() {
		NoSecurity()

		Payload(func() {
			Attribute("return_to", String, "Optional URL to return the user to after login. Relative paths and absolute URLs whose origin is in the admin allowed-origins list are accepted.")
			Attribute("prompt", String, "Optional OAuth prompt parameter forwarded to the provider. Pass 'none' to attempt silent re-authentication.")
		})

		Result(func() {
			Required("location", "state_cookie")
			Attribute("location", String, "The URL to redirect the user to for Google authentication")
			Attribute("state_cookie", String, "Short-lived CSRF state value set as a cookie for sanity-checking the callback")
		})

		HTTP(func() {
			GET("/admin/auth.login")
			Param("return_to")
			Param("prompt")

			Response(StatusTemporaryRedirect, func() {
				Header("location:Location", String)
				Cookie(fmt.Sprintf("state_cookie:%s", constants.AdminLoginStateCookie), String, "CSRF state cookie for sanity-checking the callback")
				CookieMaxAge(600)
				CookieHTTPOnly()
				CookieSameSite(CookieSameSiteLax)
				CookieSecure()
			})
		})
	})

	Method("callback", func() {
		NoSecurity()

		Payload(func() {
			Required("state_param")
			Attribute("code", String, "The authorization code returned by the provider on success")
			Attribute("state_param", String, "The state parameter returned, which should match the one generated in the login step")
			Attribute("state_cookie", String, "The state cookie value for CSRF sanity checking against the state parameter")
			Attribute("error", String, "OAuth error code returned by the provider (e.g. login_required for prompt=none failures)")
			Attribute("error_description", String, "Human-readable OAuth error description")
		})

		Result(func() {
			Required("location", "session_id")
			Attribute("location", String, "The URL to redirect the client to after processing the callback")
			Attribute("session_id", String, "The admin session cookie value")
		})

		HTTP(func() {
			GET("/admin/auth.callback")
			Param("code")
			Param("state_param:state")
			Param("error")
			Param("error_description")
			Cookie(fmt.Sprintf("state_cookie:%s", constants.AdminLoginStateCookie), String)

			Response(StatusTemporaryRedirect, func() {
				Header("location:Location", String)
				Cookie(fmt.Sprintf("session_id:%s", constants.AdminSessionCookie), String, "Admin session cookie")
				CookieHTTPOnly()
				CookieSameSite(CookieSameSiteLax)
				CookieSecure()
			})
		})
	})

	Method("logout", func() {
		NoSecurity()

		Payload(func() {
			Attribute("session_id", String, "The session cookie value to clear for logging out")
		})

		HTTP(func() {
			POST("/admin/auth.logout")
			Cookie(fmt.Sprintf("session_id:%s", constants.AdminSessionCookie), String)

			Response(StatusNoContent)
		})
	})

	Method("getSession", func() {
		Payload(func() { security.AdminAuthPayload() })
		Result(AdminSession)
		HTTP(func() { GET("/admin/session.get"); Response(StatusOK) })
		Meta("openapi:operationId", "adminGetSession")
	})

	Method("getOrganizationFeatures", func() {
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String)
			Required("organization_id")
		})
		Result(shared.ProductFeatures)
		HTTP(func() { GET("/admin/organization.features"); Param("organization_id"); Response(StatusOK) })
		Meta("openapi:operationId", "adminGetOrganizationFeatures")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"AdminOrganizationFeatures"}`)
	})

	Method("setOrganizationFeature", func() {
		Payload(func() {
			Meta("openapi:typename", "SetOrganizationFeatureRequestBody")
			security.AdminAuthPayload()
			Attribute("organization_id", String)
			Attribute("feature_name", shared.ProductFeatureName)
			Attribute("enabled", Boolean)
			Required("organization_id", "feature_name", "enabled")
		})
		Result(shared.ProductFeatures)
		HTTP(func() { POST("/admin/organization.features"); Response(StatusOK) })
		Meta("openapi:operationId", "adminSetOrganizationFeature")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"SetAdminOrganizationFeature"}`)
	})

	Method("getOrganizationChatAnalysisSettings", func() {
		Payload(func() { security.AdminAuthPayload(); Attribute("organization_id", String); Required("organization_id") })
		Result(AdminChatAnalysisSettings)
		HTTP(func() { GET("/admin/organization.chatAnalysisSettings"); Param("organization_id"); Response(StatusOK) })
		Meta("openapi:operationId", "adminGetOrganizationChatAnalysisSettings")
	})

	Method("setOrganizationChatAnalysisSettings", func() {
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String)
			Attribute("judge", String, func() { Enum("work_units", "business_memory") })
			Attribute("enabled", Boolean)
			Attribute("daily_cap", Int, func() { Minimum(0); Maximum(10000) })
			Required("organization_id", "judge", "enabled", "daily_cap")
		})
		Result(AdminChatAnalysisSettings)
		HTTP(func() { POST("/admin/organization.chatAnalysisSettings"); Response(StatusOK) })
		Meta("openapi:operationId", "adminSetOrganizationChatAnalysisSettings")
	})

	Method("triggerOrganizationChatAnalysis", func() {
		Payload(func() {
			Meta("openapi:typename", "TriggerOrganizationChatAnalysisRequestBody")
			security.AdminAuthPayload()
			Attribute("organization_id", String)
			Required("organization_id")
		})
		Result(AdminChatAnalysisTriggerResult)
		HTTP(func() { POST("/admin/organization.chatAnalysisTrigger"); Response(StatusOK) })
		Meta("openapi:operationId", "adminTriggerOrganizationChatAnalysis")
	})

	Method("openOrganizationInDashboard", func() {
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String)
			Attribute("project_id", String, "Opens this live project of the organization on its Overview instead of the organization's home.", func() { Format(FormatUUID) })
			Attribute("connection_problem_key", String, "Opens this suspected connection problem on the project's Overview. Needs project_id.", func() { Pattern("^[0-9a-f]{32}$") })
			Required("organization_id")
		})
		Result(AdminDashboardRedirect)
		HTTP(func() {
			POST("/admin/organization.open-dashboard")
			Param("organization_id")
			Param("project_id")
			Param("connection_problem_key")
			Response(StatusSeeOther, func() { Header("location:Location"); Header("cache_control:Cache-Control") })
		})
		Meta("openapi:operationId", "adminOpenOrganizationInDashboard")
	})

	Method("getProject", func() {
		Description("Returns full admin details for a project by id or slug, including aggregated counts of child resources.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id_or_slug")

			Attribute("id_or_slug", String, "Project ID or slug.")
			Attribute("organization_id_or_slug", String, "Organization the project must belong to, by id or slug. A project outside it is reported as not found. Optional, because the global project lookup has no organization to scope by.")
		})

		Result(AdminProjectDetail)

		HTTP(func() {
			GET("/admin/project.get")

			Param("id_or_slug")
			Param("organization_id_or_slug")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminGetProject")
	})

	Method("setOrganizationEmailSuppression", func() {
		Description("Sets or clears manual routine nonmarketing email suppression. Clearing it never changes automatic trial suppression, trial state, or marketing consent.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("id", String, "Exact canonical organization ID.")
			Attribute("suppressed", Boolean, "Desired manual suppression setting.")
			Required("id", "suppressed")
		})
		Result(AdminOrganization)
		HTTP(func() { POST("/admin/organization.emailSuppression.set"); Response(StatusOK) })
		Meta("openapi:operationId", "adminSetOrganizationEmailSuppression")
		Meta("openapi:extension:x-speakeasy-name-override", "setOrganizationEmailSuppression")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name":"SetOrganizationEmailSuppression"}`)
	})

	Method("updateOrganization", func() {
		Description("Updates admin-managed fields on an organization. At least one of account_type, whitelisted or internal must be supplied. internal must be sent on its own.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id")

			Attribute("id", String, "Organization ID.")
			Attribute("account_type", String, "New gram_account_type (free, pro, payg, or enterprise).", func() {
				Enum(accountTypes...)
			})
			Attribute("whitelisted", Boolean, "New whitelisted flag.")
			Attribute("internal", Boolean, "New internal flag. Cannot be combined with account_type or whitelisted.")

			// Generated examples fill every attribute, which this method
			// rejects: internal is sent on its own.
			Example(map[string]any{"id": "abc123", "account_type": "pro", "whitelisted": false})
		})

		Result(AdminOrganization)

		HTTP(func() {
			POST("/admin/organization.update")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminUpdateOrganization")
	})

	Method("bulkUpdateAccountType", func() {
		Description("Sets one account type on many organizations in a single statement. An ID that matches no organization is reported back rather than failing the batch, so a stale ID costs the operator that row and not the whole call.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("ids", "account_type")

			Attribute("ids", ArrayOf(String, func() {
				MinLength(1)
			}), "Organization IDs to update.", func() {
				MinLength(1)
				MaxLength(constants.MaxBulkAccountTypeIDs)
			})
			Attribute("account_type", String, "New gram_account_type for every listed organization.", func() {
				Enum(accountTypes...)
			})
		})

		Result(AdminBulkUpdateAccountTypeResult)

		HTTP(func() {
			POST("/admin/organizations.bulkUpdateAccountType")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminBulkUpdateAccountType")
	})

	Method("disableOrganization", func() {
		Description("Disables an organization, recording the moment of the action in disabled_at. Idempotent: disabling an already-disabled organization keeps the original timestamp.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id")

			// Disable and enable take structurally identical payloads, and Goa's
			// OpenAPI emitter deduplicates request bodies by shape, so without an
			// explicit typename both endpoints publish the same schema name.
			Meta("openapi:typename", "DisableOrganizationRequestBody")

			Attribute("id", String, "Organization ID.", func() {
				MinLength(1)
			})
		})

		Result(AdminOrganization)

		HTTP(func() {
			POST("/admin/organization.disable")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminDisableOrganization")
	})

	Method("enableOrganization", func() {
		Description("Re-enables a disabled organization by clearing disabled_at. Idempotent: an organization that is already active is unaffected.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id")

			// See disableOrganization for why this needs an explicit typename.
			Meta("openapi:typename", "EnableOrganizationRequestBody")

			Attribute("id", String, "Organization ID.", func() {
				MinLength(1)
			})
		})

		Result(AdminOrganization)

		HTTP(func() {
			POST("/admin/organization.enable")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminEnableOrganization")
	})

	Method("resolveOrganizations", func() {
		Description("Looks up organizations by id and by slug without changing anything. Useful wherever a caller holds a list of identifiers, such as one read from a file, and needs to know what each points at, for example to show an operator the targets of a bulk operation before confirming it. Identifiers that match nothing are reported back rather than failing the call.")

		Payload(func() {
			security.AdminAuthPayload()

			Attribute("ids", ArrayOf(String, func() {
				MinLength(1)
			}), fmt.Sprintf("Organization IDs to look up. Together with slugs, at most %d identifiers.", constants.MaxResolveOrganizationsBatch), func() {
				MaxLength(constants.MaxResolveOrganizationsBatch)
			})
			Attribute("slugs", ArrayOf(String, func() {
				MinLength(1)
			}), fmt.Sprintf("Organization slugs to look up. Together with ids, at most %d identifiers.", constants.MaxResolveOrganizationsBatch), func() {
				MaxLength(constants.MaxResolveOrganizationsBatch)
			})
		})

		Result(AdminResolveOrganizationsResult)

		HTTP(func() {
			POST("/admin/organizations.resolve")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminResolveOrganizations")
	})

	Method("bulkDisableOrganizations", func() {
		Description("Disables many organizations in one transaction: each is removed from the whitelist and has disabled_at stamped, keeping the original timestamp when it was already disabled. An ID that matches no organization is reported back rather than failing the batch.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("ids")

			Attribute("ids", ArrayOf(String, func() {
				MinLength(1)
			}), "Organization IDs to disable.", func() {
				MinLength(1)
				MaxLength(constants.MaxBulkDisableOrganizations)
			})
		})

		Result(AdminBulkDisableOrganizationsResult)

		HTTP(func() {
			POST("/admin/organizations.bulkDisable")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminBulkDisableOrganizations")
	})

	Method("getOrganization", func() {
		Description("Returns full admin details for a single organization by id or slug.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id_or_slug")

			Attribute("id_or_slug", String, "Organization ID or slug.")
		})

		Result(AdminOrganization)

		HTTP(func() {
			GET("/admin/organization.get")

			Param("id_or_slug")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminGetOrganization")
	})

	Method("listOrganizationMembers", func() {
		Description("Lists members of an organization (admin view, no auth scoping).")

		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id")

			Attribute("organization_id", String, "Organization ID.")
		})

		Result(AdminListOrganizationMembersResult)

		HTTP(func() {
			GET("/admin/organization.members")

			Param("organization_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminListOrganizationMembers")
	})

	Method("listOrganizationProjects", func() {
		Description("Lists projects belonging to an organization (admin view, no auth scoping).")

		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id")

			Attribute("organization_id", String, "Organization ID.")
		})

		Result(AdminListOrganizationProjectsResult)

		HTTP(func() {
			GET("/admin/organization.projects")

			Param("organization_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminListOrganizationProjects")
	})

	Method("listProjectMcpServers", func() {
		Description("Lists the MCP servers in a project (admin view, no auth scoping).")

		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id", "project_id")

			Attribute("organization_id", String, "Organization the project must belong to. A project outside it is reported as not found.")
			Attribute("project_id", String, "Project ID.", func() { Format(FormatUUID) })
		})

		Result(AdminListProjectMcpServersResult)

		HTTP(func() {
			GET("/admin/project.mcpServers")

			Param("organization_id")
			Param("project_id")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminListProjectMcpServers")
	})

	Method("listOrganizationActivity", func() {
		Description("Lists activity belonging to an organization for admin operators.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id")

			Attribute("organization_id", String, "Organization ID.")
			Attribute("cursor", String, "Cursor for paginating through organization activity.")
		})

		Result(AdminListOrganizationActivityResult)

		HTTP(func() {
			GET("/admin/organization.activity")

			Param("organization_id")
			Param("cursor")
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "adminListOrganizationActivity")
	})

	Method("listUsers", func() {
		Description("Staff-only active user discovery.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("q", String)

			Attribute("page", Int, func() { Minimum(1) })
			Attribute("limit", Int, func() { Minimum(1); Maximum(100) })
		})
		Result(AdminListUsersResult)
		HTTP(func() {
			GET("/admin/users.list")
			Param("q")
			Param("page")
			Param("limit")
			Response(StatusOK)
		})
		Meta("openapi:operationId", "adminListUsers")
	})

	Method("listUserOrganizations", func() {
		Description("Staff-only active user discovery.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("user_id", String)
			Required("user_id")
			Attribute("page", Int, func() { Minimum(1) })
			Attribute("limit", Int, func() { Minimum(1); Maximum(100) })
		})
		Result(AdminListUserOrganizationsResult)
		HTTP(func() {
			GET("/admin/users.organizations.list")
			Param("user_id")
			Param("page")
			Param("limit")
			Response(StatusOK)
		})
		Meta("openapi:operationId", "adminListUserOrganizations")
	})

	Method("listOrganizations", func() {
		Description("Lists organizations for platform admin operations with optional search and filters. Defaults to created_at descending, with id ascending to break ties.")

		Payload(func() {
			security.AdminAuthPayload()

			Attribute("q", String, "Search term, trimmed of surrounding whitespace. Matches name and slug as a case-insensitive substring, with % and _ taken literally, and matches organization id and WorkOS id exactly, ignoring case. All filters apply even to exact ID matches.")
			Attribute("account_type", String, "Filter by a single gram_account_type (e.g. free, pro, payg, enterprise). Superseded by account_types, which it joins as one more member of the same set.")
			Attribute("account_types", ArrayOf(String), "Match any of these gram_account_type values. Empty matches every account type. A value no organization carries matches nothing rather than failing the request.")
			Attribute("trial_states", ArrayOf(String), "Match any of running, ending_soon, expired, demoted, converted or none. Empty matches every trial state. An unrecognised value matches nothing rather than failing the request.")
			Attribute("disabled_status", String, "Organization status: all (default), active (disabled_at IS NULL), or disabled (disabled_at IS NOT NULL). Applies even to exact ID matches.", func() { Enum("all", "active", "disabled") })
			Attribute("whitelisted", Boolean, "Whitelist filter: true matches only whitelisted organizations, false only organizations that are not whitelisted. Omitted matches both. Applies even to exact ID matches.")
			Attribute("internal_status", String, "Internal label: all (default), internal (marked internal by staff), or external (not marked). Applies even to exact ID matches.", func() { Enum("all", "internal", "external") })
			Attribute("min_members", Int64, "Inclusive minimum active member count, from 0 through 9223372036854775807. The generated TypeScript SDK accepts bigint. The handwritten admin client accepts safe integers or decimal strings; use decimal strings above Number.MAX_SAFE_INTEGER.", func() { Minimum(0) })
			Attribute("max_members", Int64, "Inclusive maximum active member count, from 0 through 9223372036854775807. Must be at least min_members. The generated TypeScript SDK accepts bigint. The handwritten admin client accepts safe integers or decimal strings; use decimal strings above Number.MAX_SAFE_INTEGER.", func() { Minimum(0) })
			Attribute("created_from", String, "Inclusive creation date in strict YYYY-MM-DD UTC calendar format. Each date bound is optional; must not be after created_to.")
			Attribute("created_to", String, "Inclusive creation date in strict YYYY-MM-DD UTC calendar format. Includes the entire UTC day, implemented as an exclusive bound at the following midnight.")
			Attribute("cursor", String, "Pagination cursor: id of the last item from the previous page in created_at descending, id ascending order. The anchor is resolved regardless of filters; a deleted or unknown id returns an empty page. Ignored when sort or page is supplied.")
			Attribute("limit", Int, "Page size (default 50, max 100).")
			Attribute("sort", String, "Column to sort by: name, slug, account_type, account_tier, member_count, created_at, disabled_at or trial_ends_at. account_tier ranks enterprise first, then pro and payg, then free, then any other account type; desc reverses that order. Omitted or unknown values use created_at descending. Ties always sort by id ascending. Supplying it selects offset paging.")
			Attribute("direction", String, "Sort direction, asc or desc, applied to the column named by sort. Any other value sorts ascending. Ignored when sort is omitted or unknown, preserving the newest-first default. On its own it does not select offset paging.")
			Attribute("page", Int, "1-based page number for offset paging (default 1). Supplying it selects offset paging.")
		})

		Result(AdminListOrganizationsResult)

		HTTP(func() {
			GET("/admin/organizations.list")

			Param("q")
			Param("account_type")
			Param("account_types")
			Param("trial_states")
			Param("disabled_status")
			Param("whitelisted")
			Param("internal_status")
			Param("min_members")
			Param("max_members")
			Param("created_from")
			Param("created_to")
			Param("cursor")
			Param("limit")
			Param("sort")
			Param("direction")
			Param("page")
			Response(StatusOK)
		})

		shared.CursorPagination()
		Meta("openapi:operationId", "adminListOrganizations")
	})

	// Appended rather than inserted mid-block, and that is a diff-size choice
	// and nothing more. Generated type names come from the method name, so
	// position cannot rename anything; appending only keeps goa from reordering
	// the declarations below it. Measured on this change, appending cost 19
	// deleted lines under server/gen where the disable and enable slice's
	// mid-block insert churned 3777 lines of types.go.
	//
	// The one positional effect that is real is the one disableOrganization
	// above documents: the OpenAPI emitter deduplicates structurally identical
	// request bodies and names the shared schema after whichever method it met
	// first. rearmTrial below shares this {id, days} shape and carries the
	// explicit typename, so this one keeps the generated name.
	Method("extendTrial", func() {
		Description("Extends a running enterprise trial by adding days to its current end date. Only a running trial can be extended: one that has converted, has been demoted, or has already expired is rejected rather than re-armed.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id", "days")

			Attribute("id", String, "Organization ID.", func() {
				MinLength(1)
			})
			Attribute("days", Int, "Number of days to add to the trial's current end date.", func() {
				Minimum(constants.MinTrialExtensionDays)
				Maximum(constants.MaxTrialExtensionDays)
			})
		})

		Result(AdminOrganization)

		HTTP(func() {
			POST("/admin/trial.extend")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminExtendTrial")
	})

	// Appended rather than inserted, for the diff-size reason the note above
	// extendTrial gives: position cannot rename a generated type, but inserting
	// mid-block makes goa reorder every declaration below it. A new method goes
	// after this one.
	Method("createOrganization", func() {
		Description("Creates an organization in WorkOS and in Speakeasy, so an operator does not have to leave the admin app for the WorkOS dashboard. The organization starts with no members, is not whitelisted, and gets no trial. Idempotent against the WorkOS organization webhook: the Speakeasy ID is derived from the WorkOS ID, so both writers converge on one row.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("url", "ownership_confirmed")
			Meta("openapi:typename", "CreateOrganizationRequestBody")
			Attribute("url", String, "Company HTTP(S) URL or bare hostname. The exact normalized hostname becomes the verified email domain.", func() {
				MinLength(1)
			})
			Attribute("name", String, "Organization display name. When omitted, a name is derived from the registrable company domain.", func() {
				MinLength(1)
				MaxLength(100)
			})
			Attribute("slug", String, "Preferred organization URL slug. When omitted, a unique slug is derived from the organization name. Explicit slugs use lowercase letters, numbers, and hyphens.", func() {
				MinLength(2)
				MaxLength(100)
				Pattern("^[a-z0-9]+(?:-[a-z0-9]+)*$")
			})
			Attribute("ownership_confirmed", Boolean, "The operator confirms that domain ownership was established outside this form.")
		})

		Result(AdminOrganization)

		HTTP(func() {
			POST("/admin/organization.create")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminCreateOrganization")
	})

	// Appended, not inserted: see the note above extendTrial. New methods go last.
	Method("rearmTrial", func() {
		Description("Puts a demoted enterprise trial back on: restores the organization's account type and whitelist flag, revives its model provider keys, and gives the trial a fresh run of the given length counted from now. Only a demoted trial can be re-armed; one that has converted or is already running is rejected.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id", "days")

			// Shares extendTrial's body shape, and the OpenAPI emitter names a
			// deduplicated schema after the first method it met.
			Meta("openapi:typename", "RearmTrialRequestBody")

			Attribute("id", String, "Organization ID.", func() {
				MinLength(1)
			})
			Attribute("days", Int, "Number of days the re-armed trial runs for, counted from now.", func() {
				Minimum(constants.MinTrialRearmDays)
				Maximum(constants.MaxTrialRearmDays)
			})
		})

		Result(AdminOrganization)

		HTTP(func() {
			POST("/admin/trial.rearm")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminRearmTrial")
	})

	Method("getOrganizationStats", func() {
		Description("Returns platform-wide organization counts for the strip above the organizations list. Every figure counts the whole platform: none of them narrows to the caller's list filters, so the strip does not move when an operator filters.")

		Payload(func() {
			security.AdminAuthPayload()
		})

		Result(AdminOrganizationStats)

		HTTP(func() {
			GET("/admin/organizations.stats")

			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminGetOrganizationStats")
	})

	Method("repairInferenceKey", func() {
		Description("Removes explicitly selected known disable causes without changing tier, credits, or runtime. Staff confirmation and reason required.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String)
			Attribute("key_type", String, func() { Enum("chat", "internal") })
			Attribute("remove_causes", ArrayOf(String, func() {
				Enum("admin_lock", "trial_demotion", "billing_inactive")
			}), "Unique known disable causes to remove.", func() {
				MinLength(1)
				MaxLength(3)
			})
			Attribute("confirmation", String, "Exact staff confirmation: I know what I'm doing", func() {
				Enum("I know what I'm doing")
			})
			Attribute("reason", String, "Nonblank audit reason, at most 2000 UTF-8 bytes (enforced by the handler).", func() {
				MinLength(1)
			})
			Required("organization_id", "key_type", "remove_causes", "confirmation", "reason")
		})
		Result(AdminInferenceKeyRepairResult)
		HTTP(func() { POST("/admin/organization.repairInferenceKey"); Response(StatusOK) })
		Meta("openapi:operationId", "adminRepairInferenceKey")
	})

	Method("getInferenceKeys", func() {
		Description("Returns the configured state of every materialized platform-managed OpenRouter key for an organization.")
		Payload(func() { security.AdminAuthPayload(); Required("organization_id"); Attribute("organization_id", String) })
		Result(ArrayOf(AdminInferenceKey))
		HTTP(func() { GET("/admin/organization.inferenceKeys"); Param("organization_id"); Response(StatusOK) })
		Meta("openapi:operationId", "adminGetInferenceKeys")
	})

	Method("setInferenceKeyMonthlyLimit", func() {
		Description("Sets the monthly limit for one materialized platform-managed OpenRouter key.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id", "key_type", "monthly_credits")
			Attribute("organization_id", String)
			Attribute("key_type", String, func() { Enum("chat", "internal") })
			Attribute("monthly_credits", Int, func() {
				Minimum(constants.MinimumPaygSpendCapUSD)
				Maximum(constants.MaximumPaygSpendCapUSD)
			})
			Meta("openapi:typename", "SetInferenceKeyMonthlyLimitRequestBody")
		})
		Result(AdminInferenceKeyLimit)
		HTTP(func() { POST("/admin/organization.setInferenceKeyMonthlyLimit"); Response(StatusOK) })
		Meta("openapi:operationId", "adminSetInferenceKeyMonthlyLimit")
	})

	Method("getInferenceSpendHistory", func() {
		Description("Returns up to twelve complete UTC calendar months of recorded inference spend for an organization.")
		Payload(func() { security.AdminAuthPayload(); Required("organization_id"); Attribute("organization_id", String) })
		Result(ArrayOf(AdminInferenceSpendMonth))
		HTTP(func() { GET("/admin/organization.inferenceSpendHistory"); Param("organization_id"); Response(StatusOK) })
		Meta("openapi:operationId", "adminGetInferenceSpendHistory")
	})

	Method("getPaygBillingSummary", func() {
		Description("Returns current PAYG usage and estimated cost for an organization.")
		Payload(func() { security.AdminAuthPayload(); Required("organization_id"); Attribute("organization_id", String) })
		Result(AdminPaygBillingSummary)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/organization.paygBillingSummary")
			Param("organization_id")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminGetPaygBillingSummary")
	})

	Method("getStripeCustomer", func() {
		Description("Returns Stripe customer details for confirmation before assigning the customer to an organization.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id", "stripe_customer_id")
			Attribute("organization_id", String)
			Attribute("stripe_customer_id", String, func() {
				Pattern(`^cus_[A-Za-z0-9_]+$`)
				MaxLength(255)
			})
		})
		Result(AdminStripeCustomer)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/organization.stripeCustomer")
			Param("organization_id")
			Param("stripe_customer_id")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminGetStripeCustomer")
	})

	Method("setStripeCustomer", func() {
		Description("Sets an organization's Stripe customer ID when it has no existing Stripe customer or subscription.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id", "stripe_customer_id")
			Attribute("organization_id", String)
			Attribute("stripe_customer_id", String, func() {
				Pattern(`^cus_[A-Za-z0-9_]+$`)
				MaxLength(255)
			})
			Meta("openapi:typename", "SetStripeCustomerRequestBody")
		})
		Result(AdminOrganization)
		declareUnavailable()
		HTTP(func() {
			POST("/admin/organization.setStripeCustomer")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminSetStripeCustomer")
	})

	Method("setAdoptionDashboardUrl", func() {
		Description("Sets or clears the link to an organization's adoption dashboard shown on the admin overview. An empty or absent URL clears it.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id")
			Attribute("organization_id", String)
			Attribute("adoption_dashboard_url", String, func() {
				Description("An https URL, or empty to clear the link.")
				MaxLength(2048)
			})
			Meta("openapi:typename", "SetAdoptionDashboardUrlRequestBody")
		})
		Result(AdminOrganization)
		HTTP(func() {
			POST("/admin/organization.setAdoptionDashboardUrl")
			Response(StatusOK)
		})
		Meta("openapi:operationId", "adminSetAdoptionDashboardUrl")
		Meta("openapi:extension:x-speakeasy-name-override", "setAdoptionDashboardUrl")
	})

	Method("getStripeSubscription", func() {
		Description("Returns the live Stripe subscription and payment state for an organization.")
		Payload(func() { security.AdminAuthPayload(); Required("organization_id"); Attribute("organization_id", String) })
		Result(AdminStripeSubscription)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/organization.stripeSubscription")
			Param("organization_id")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminGetStripeSubscription")
	})

	Method("cancelStripeSubscription", func() {
		Description("Schedules an organization's PAYG subscription to cancel at period end.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id")
			Attribute("organization_id", String)
			Meta("openapi:typename", "CancelStripeSubscriptionRequestBody")
		})
		Result(AdminStripeSubscription)
		declareUnavailable()
		HTTP(func() {
			POST("/admin/organization.cancelStripeSubscription")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminCancelStripeSubscription")
	})

	Method("resumeStripeSubscription", func() {
		Description("Removes a scheduled period-end cancellation from an organization's PAYG subscription.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id")
			Attribute("organization_id", String)
			Meta("openapi:typename", "ResumeStripeSubscriptionRequestBody")
		})
		Result(AdminStripeSubscription)
		declareUnavailable()
		HTTP(func() {
			POST("/admin/organization.resumeStripeSubscription")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminResumeStripeSubscription")
	})

	Method("markEnterpriseTrialConverted", func() {
		Description("Records that an organization's enterprise trial converted to a signed contract.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id")
			Meta("openapi:typename", "MarkEnterpriseTrialConvertedRequestBody")

			Attribute("id", String, "Organization ID.", func() {
				MinLength(1)
			})
		})

		Result(MarkEnterpriseTrialConvertedResult)

		HTTP(func() {
			POST("/admin/trial.convert")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminMarkEnterpriseTrialConverted")
	})

	remoteSessionIssuerMethods()
	platformAssetMethods()

	// Appended, not inserted: see the note above extendTrial. New methods go last.
	Method("startTrial", func() {
		Description("Starts a new enterprise trial for an organization that has never trialled, or restarts one that has expired without converting or being demoted. Sets the account type, whitelist flag, trial entitlements and a fresh runway counted from now. A running, demoted or converted trial is rejected: those are extend, re-arm and a contract.")

		Payload(func() {
			security.AdminAuthPayload()
			Required("id", "days")

			// Shares extendTrial's body shape, and the OpenAPI emitter names a
			// deduplicated schema after the first method it met.
			Meta("openapi:typename", "StartTrialRequestBody")

			Attribute("id", String, "Organization ID.", func() {
				MinLength(1)
			})
			Attribute("days", Int, "Number of days the trial runs for, counted from now.", func() {
				Minimum(constants.MinTrialStartDays)
				Maximum(constants.MaxTrialStartDays)
			})
		})

		Result(AdminOrganization)

		HTTP(func() {
			POST("/admin/trial.start")
			Response(StatusOK)
		})

		Meta("openapi:operationId", "adminStartTrial")
	})

	Method("changeTrialEndDate", func() {
		Description("Sets a running trial's end date to a future instant, shortening or extending it without restarting the trial.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("id", "ends_at")
			Attribute("id", String, "Organization ID.", func() { MinLength(1) })
			Attribute("ends_at", String, "New trial end date in UTC.", func() { Format(FormatDateTime) })
		})
		Result(AdminOrganization)
		HTTP(func() {
			POST("/admin/trial.changeEndDate")
			Response(StatusOK)
		})
		Meta("openapi:operationId", "adminChangeTrialEndDate")
	})

	Method("getMeterUsage", func() {
		Description("Returns totals-only ordinary meter usage for an organization over a bounded UTC-day window.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String, "Organization ID or canonical slug.")
			Attribute("family", String, func() {
				Enum("agent_session_storage", "mcp_bandwidth", "risk_content_scans")
			})
			Attribute("from", String, "Inclusive UTC midnight reporting boundary. Must be paired with to.", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Exclusive UTC midnight reporting boundary. Must be paired with from and no later than three calendar months after from.", func() {
				Format(FormatDateTime)
			})
			Required("organization_id", "family")
		})
		Result(AdminMeterUsageResponse)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/organizations.getMeterUsage")
			Param("organization_id")
			Param("family")
			Param("from")
			Param("to")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminGetMeterUsage")
	})

	Method("getSpendBreakdown", func() {
		Description("Returns exact current PAYG list-price estimates for an organization's three metered products over a maximum of three calendar months. Available for every organization regardless of account type or subscription state.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("organization_id", String, "Organization ID or canonical slug.")
			Attribute("from", String, "Inclusive UTC midnight reporting boundary. Must be paired with to.", func() {
				Format(FormatDateTime)
			})
			Attribute("to", String, "Exclusive UTC midnight reporting boundary. Must be paired with from and no later than three calendar months after from, clamped to the target month's last day.", func() {
				Format(FormatDateTime)
			})
			Required("organization_id")
		})
		Result(AdminSpendBreakdownResponse)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/organization.spendBreakdown")
			Param("organization_id")
			Param("from")
			Param("to")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminGetSpendBreakdown")
		Meta("openapi:extension:x-speakeasy-name-override", "getSpendBreakdown")
	})

	supportMatrixMethods()
	supportCoverageMethods()
	mcpServerHealthMethods()
	hookClientsMethods()
	hookFleetMethods()
	connectionProblemMethods()
	registryDesign()
	aiCatalogMethods()
	aiCatalogWriteMethods()
	cimdClientCandidateMethods()
	onboardingStackMethods()
	onboardingPlaybookMethods()
	signupOfferMethods()
	selfServeMethods()
	platformMCPFeedbackMethods()

	Method("getStripeSubscriptionCandidate", func() {
		Description("Returns eligible live Stripe subscription details before linking it to a free, PAYG, or unconverted enterprise trial organization with a matching Stripe customer.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id", "stripe_subscription_id")
			Attribute("organization_id", String)
			Attribute("stripe_subscription_id", String, func() {
				Pattern(`^sub_[A-Za-z0-9_]+$`)
				MaxLength(255)
			})
		})
		Result(AdminStripeSubscriptionCandidate)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/organization.stripeSubscriptionCandidate")
			Param("organization_id")
			Param("stripe_subscription_id")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminGetStripeSubscriptionCandidate")
	})

	Method("setStripeSubscription", func() {
		Description("Links an eligible existing Stripe subscription and atomically activates PAYG for free organizations or unconverted enterprise trials. Existing PAYG organizations retain their access policy. Verifies customer ownership, preserves existing subscription links and redeemed partner anchors, and accepts same-subscription retries.")
		Payload(func() {
			security.AdminAuthPayload()
			Required("organization_id", "stripe_subscription_id")
			Attribute("organization_id", String)
			Attribute("stripe_subscription_id", String, func() {
				Pattern(`^sub_[A-Za-z0-9_]+$`)
				MaxLength(255)
			})
			Meta("openapi:typename", "SetStripeSubscriptionRequestBody")
		})
		Result(AdminOrganization)
		declareUnavailable()
		HTTP(func() {
			POST("/admin/organization.setStripeSubscription")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminSetStripeSubscription")
	})

	// Appended, not inserted: see the note above extendTrial. New methods go last.
	Method("listCustomerUsage", func() {
		Description("Returns estimated usage at current PAYG list prices for every active paying organization: enterprise organizations not on a running or ending trial, and pro or payg organizations that never trialled.")
		Payload(func() {
			security.AdminAuthPayload()
			Attribute("interval", String, "Chart bucketing. monthly gives one bucket per billing cycle over the last six cycles. daily and weekly bucket the current cycle.", func() {
				Enum("daily", "weekly", "monthly")
				Default("monthly")
			})
		})
		Result(AdminCustomerUsageResponse)
		declareUnavailable()
		HTTP(func() {
			GET("/admin/organizations.customerUsage")
			Param("interval")
			Response(StatusOK)
			declareUnavailableResponse()
		})
		Meta("openapi:operationId", "adminListCustomerUsage")
		Meta("openapi:extension:x-speakeasy-name-override", "listCustomerUsage")
	})

	mcpAuthBackfillMethods()
	mcpConnectBackfillMethods()
	chatTranscriptBackfillMethods()
	projectRedeployMethods()
	apiKeyRevocationMethods()
	idleAPIKeyRevocationMethods()
	customDomainMethods()
	platformExternalCredentialMethods()
	memoryEvalMethods()
	assistantMethods()
	hooksRolloutMethods()
	organizationEncryptionMethods()
	pluginRepositoryMigrationMethods()
	dcrRolloutMethods()
})
