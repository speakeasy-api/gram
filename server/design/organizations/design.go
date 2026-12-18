package organizations

import (
	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/oops"
	. "goa.design/goa/v3/dsl"
)

var _ = Service("organizations", func() {
	Description("Organization membership, invitations, and directory.")
	Security(security.Session)
	shared.DeclareErrorResponses()

	Method("get", func() {
		Description("Get the active organization from the session.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(shared.Organization)

		HTTP(func() {
			GET("/rpc/organizations.get")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getOrganization")
		Meta("openapi:extension:x-speakeasy-name-override", "get")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "Organization"}`)
	})

	Method("getGateway", func() {
		Description("Get the active organization's gateway: one MCP URL that gives each member every MCP server in the organization they can reach, signed in through the organization's own MCP sign-in. It is served while the organization owns exactly one organization-level MCP sign-in, on the platform host, so not for an organization whose custom domain restricts access to an IP allowlist, not while an organization admin has turned it off, and not for a disabled organization. Requires org:read.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(OrganizationGateway)

		HTTP(func() {
			GET("/rpc/organizations.getGateway")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getOrganizationGateway")
		Meta("openapi:extension:x-speakeasy-name-override", "getGateway")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OrganizationGateway"}`)
	})

	Method("getProjectGateway", func() {
		Description("Get the selected project's Project Gateway: the organization's gateway limited to that project's MCP servers. It is served under the same conditions as the organization's gateway. Requires project:read.")

		Security(security.Session, security.ProjectSlug)

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
		})

		Result(ProjectGateway)

		HTTP(func() {
			GET("/rpc/organizations.getProjectGateway")
			security.SessionHeader()
			security.ProjectHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getProjectGateway")
		Meta("openapi:extension:x-speakeasy-name-override", "getProjectGateway")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ProjectGateway"}`)
	})

	Method("sendInvite", func() {
		Description("Send a WorkOS invitation for the active organization.")

		Payload(func() {
			Attribute("email", String, "Email address to invite.", func() {
				Format(FormatEmail)
				MaxLength(constants.MaxEmailAddressLength)
				Example("person@example.com")
			})
			Attribute("role_id", String, "Optional role ID for the invitee.")
			Required("email")
			security.SessionPayload()
		})

		Result(OrganizationInvitation)

		// Declared here rather than in shared.DeclareErrorResponses because only
		// the email-budgeted invitation endpoint returns it.
		Error(string(oops.CodeRateLimitExceeded), func() { Description(oops.CodeRateLimitExceeded.UserMessage()) })

		HTTP(func() {
			POST("/rpc/organizations.sendInvite")
			security.SessionHeader()
			Response(StatusOK)
			Response(string(oops.CodeRateLimitExceeded), StatusTooManyRequests, func() {
				ContentType("application/json")
			})
		})

		Meta("openapi:operationId", "sendInvite")
		Meta("openapi:extension:x-speakeasy-name-override", "sendInvite")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SendInvite"}`)
	})

	Method("revokeInvite", func() {
		Description("Revoke a pending WorkOS invitation.")

		Payload(func() {
			Attribute("invitation_id", String, "WorkOS invitation ID.")
			Required("invitation_id")
			security.SessionPayload()
		})

		HTTP(func() {
			DELETE("/rpc/organizations.revokeInvite")
			Param("invitation_id")
			security.SessionHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "revokeInvite")
		Meta("openapi:extension:x-speakeasy-name-override", "revokeInvite")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RevokeInvite"}`)
	})

	Method("updateInviteRole", func() {
		Description("Change the role assigned to a pending WorkOS invitation.")

		Payload(func() {
			Attribute("invitation_id", String, "WorkOS invitation ID.")
			Attribute("role_id", String, "Role ID to assign to the invitee.")
			Required("invitation_id", "role_id")
			security.SessionPayload()
		})

		Result(OrganizationInvitation)

		HTTP(func() {
			PUT("/rpc/organizations.updateInviteRole")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateInviteRole")
		Meta("openapi:extension:x-speakeasy-name-override", "updateInviteRole")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateInviteRole"}`)
	})

	Method("listInvites", func() {
		Description("List pending WorkOS invitations for the active organization.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(ListInvitesResult)

		HTTP(func() {
			GET("/rpc/organizations.listInvites")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listInvites")
		Meta("openapi:extension:x-speakeasy-name-override", "listInvites")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListInvites"}`)
	})

	Method("listUsers", func() {
		Description("List users in the active organization from Speakeasy organization_user_relationships.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(ListUsersResult)

		HTTP(func() {
			GET("/rpc/organizations.listUsers")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listOrganizationUsers")
		Meta("openapi:extension:x-speakeasy-name-override", "listUsers")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListOrganizationUsers"}`)
	})

	Method("removeUser", func() {
		Description("Remove a user from the active organization in Speakeasy and delete their WorkOS organization membership.")

		Payload(func() {
			Attribute("user_id", String, "Speakeasy user ID to remove.")
			Required("user_id")
			security.SessionPayload()
		})

		HTTP(func() {
			DELETE("/rpc/organizations.removeUser")
			Param("user_id")
			security.SessionHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "removeOrganizationUser")
		Meta("openapi:extension:x-speakeasy-name-override", "removeUser")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RemoveOrganizationUser"}`)
	})

	Method("revokeMemberSignIns", func() {
		Description("Revoke a member's sign-ins in the active organization, end their identity provider sessions, and revoke every MCP grant made from those sign-ins. Requires organization admin.")

		Payload(func() {
			Attribute("user_id", String, "Speakeasy user ID of the member.")
			Required("user_id")
			security.SessionPayload()
		})

		Result(shared.RevokeSignInsResult)

		HTTP(func() {
			POST("/rpc/organizations.revokeMemberSignIns")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "revokeOrganizationMemberSignIns")
		Meta("openapi:extension:x-speakeasy-name-override", "revokeMemberSignIns")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "RevokeOrganizationMemberSignIns"}`)
	})

	Method("enableWebhooks", func() {
		Description("Enable  webhooks for the active organization.")

		Payload(func() {
			security.SessionPayload()
		})

		HTTP(func() {
			POST("/rpc/organizations.enableWebhooks")
			security.SessionHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "enableWebhooks")
		Meta("openapi:extension:x-speakeasy-name-override", "enableWebhooks")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "EnableWebhooks"}`)
	})

	Method("disableWebhooks", func() {
		Description("Disable  webhooks for the active organization.")

		Payload(func() {
			security.SessionPayload()
		})

		HTTP(func() {
			POST("/rpc/organizations.disableWebhooks")
			security.SessionHeader()
			Response(StatusNoContent)
		})

		Meta("openapi:operationId", "disableWebhooks")
		Meta("openapi:extension:x-speakeasy-name-override", "disableWebhooks")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "DisableWebhooks"}`)
	})

	Method("createPortalSession", func() {
		Description("Create a webhook portal session.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(CreatePortalSessionResult)

		HTTP(func() {
			POST("/rpc/organizations.createPortalSession")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "createPortalSession")
		Meta("openapi:extension:x-speakeasy-name-override", "createPortalSession")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreatePortalSession"}`)
	})

	Method("getOnboardingStatus", func() {
		Description("Get the onboarding status for the active organization by checking WorkOS domain verification, SSO connections, and directory sync state.")

		Payload(func() {
			security.SessionPayload()
		})

		Result(OnboardingStatusResult)

		HTTP(func() {
			GET("/rpc/organizations.getOnboardingStatus")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "getOnboardingStatus")
		Meta("openapi:extension:x-speakeasy-name-override", "getOnboardingStatus")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "OnboardingStatus"}`)
	})

	Method("verifyOnboardingHooksSetup", func() {
		Description("Return recent hook events for the active organization so the onboarding wizard can confirm that coding agent instrumentation is delivering events to Speakeasy. Polled from the confirm-traffic step.")

		Payload(func() {
			Attribute("since_unix_nano", String, "Only return events with time_unix_nano greater than this value. Pass the previous response's latest_unix_nano to poll for new events. Stringified to preserve int64 precision.")
			security.SessionPayload()
		})

		Result(VerifyOnboardingHooksSetupResult)

		HTTP(func() {
			GET("/rpc/organizations.verifyOnboardingHooksSetup")
			Param("since_unix_nano")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "verifyOnboardingHooksSetup")
		Meta("openapi:extension:x-speakeasy-name-override", "verifyOnboardingHooksSetup")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "VerifyOnboardingHooksSetup"}`)
	})

	Method("sendEnterpriseAdminOnboardingEmail", func() {
		Description("Send the enterprise admin onboarding email to one or more recipients. The email links each recipient to the wizard for the active organization. Requires a signed-in platform administrator session; recipients are bounded, validated, deduplicated, and suppressed on repeat delivery per organization and recipient.")

		Payload(func() {
			Attribute("recipients", ArrayOf(String, func() {
				Format(FormatEmail)
				MaxLength(constants.MaxEmailAddressLength)
				Example("admin@example.com")
			}), "Recipient email addresses.", func() {
				MinLength(1)
				MaxLength(constants.MaxEnterpriseAdminOnboardingRecipients)
				Example([]string{"admin@example.com"})
			})
			Required("recipients")
			security.SessionPayload()
		})

		Result(SendEnterpriseAdminOnboardingEmailResult)

		HTTP(func() {
			POST("/rpc/organizations.sendEnterpriseAdminOnboardingEmail")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "sendEnterpriseAdminOnboardingEmail")
		Meta("openapi:extension:x-speakeasy-name-override", "sendEnterpriseAdminOnboardingEmail")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SendEnterpriseAdminOnboardingEmail"}`)
	})

	Method("generateWorkOSAdminPortalLink", func() {
		Description("Generate a WorkOS Admin Portal link for the given intent (e.g. dsync, sso).")

		Payload(func() {
			Attribute("intent", String, "WorkOS Admin Portal intent.", func() {
				Enum("dsync", "sso", "audit_logs", "domain_verification", "log_streams")
			})
			Attribute("return_url", String, "URL to redirect the user to after the Admin Portal session ends.", func() {
				Format(FormatURI)
			})
			Attribute("success_url", String, "URL to redirect the user to on successful completion of the Admin Portal flow.", func() {
				Format(FormatURI)
			})
			Attribute("it_contact_emails", ArrayOf(String), "IT contact email addresses displayed in the Admin Portal for end-user support.")
			Attribute("intent_options", WorkOSIntentOptions, "Per-intent configuration for the Admin Portal flow.")
			Required("intent")
			security.SessionPayload()
		})

		Result(GenerateWorkOSAdminPortalLinkResult)

		HTTP(func() {
			POST("/rpc/organizations.generateWorkOSAdminPortalLink")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "generateWorkOSAdminPortalLink")
		Meta("openapi:extension:x-speakeasy-name-override", "generateWorkOSAdminPortalLink")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "GenerateWorkOSAdminPortalLink"}`)
	})

	Method("listSetupTasks", func() {
		Description("List the fixed setup task catalog projected with organization state and completion evidence.")

		Payload(func() {
			Attribute("include_hidden", Boolean, "Include hidden tasks for platform administrators.")
			Attribute("task_key", String, "Return only this task. Eligible optional Claude Desktop capture remains accessible when hidden; other hidden tasks are staff-only.")
			security.SessionPayload()
		})

		Result(ListSetupTasksResult)

		HTTP(func() {
			GET("/rpc/organizations.listSetupTasks")
			Param("include_hidden")
			Param("task_key")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "listSetupTasks")
		Meta("openapi:extension:x-speakeasy-name-override", "listSetupTasks")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListSetupTasks"}`)
	})

	Method("updateSetupTask", func() {
		Description("Update one fixed setup task. The request must include at least one effective update: status, assignee, hidden, or clear_assignee=true. Assignee is mutually exclusive with clear_assignee=true.")

		Payload(func() {
			Attribute("task_key", String, "Stable setup task key.")
			Attribute("status", String, "Setup task status.", func() {
				Enum("todo", "in_progress", "awaiting_support", "done")
			})
			Attribute("assignee", SetupTaskAssigneeInput, "Replacement task assignee. Must not be set when clear_assignee=true.")
			Attribute("clear_assignee", Boolean, "Clear the current task assignee. Must not be true when assignee is set.")
			Attribute("hidden", Boolean, "Hide or restore the task.")
			Required("task_key")
			security.SessionPayload()
		})

		Result(SetupTask)

		HTTP(func() {
			POST("/rpc/organizations.updateSetupTask")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "updateSetupTask")
		Meta("openapi:extension:x-speakeasy-name-override", "updateSetupTask")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UpdateSetupTask"}`)
	})

	Method("submitOnboardingSurvey", func() {
		Description("Record the onboarding survey result. The server picks the use case's default playbook, which decides the setup tasks the wizard walks; progress and assignments are kept.")

		Payload(func() {
			Attribute("use_case", String, "Use case the survey answers resolved to.")
			Required("use_case")
			security.SessionPayload()
		})

		Result(ListSetupTasksResult)

		HTTP(func() {
			POST("/rpc/organizations.submitOnboardingSurvey")
			security.SessionHeader()
			Response(StatusOK)
		})

		Meta("openapi:operationId", "submitOnboardingSurvey")
		Meta("openapi:extension:x-speakeasy-name-override", "submitOnboardingSurvey")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "SubmitOnboardingSurvey"}`)
	})
})

// OrganizationInvitation is a non-sensitive admin view (no invitation token or accept URL).
var OrganizationInvitation = Type("OrganizationInvitation", func() {
	Attribute("email_delivery", String, "Delivery outcome of this send operation; omitted when reading an existing invitation. A suppressed or disabled email leaves the invitation pending.", func() {
		Enum("sent", "suppressed", "disabled")
	})
	Attribute("id", String, "WorkOS invitation ID.")
	Attribute("email", String, "Invitee email address.")
	Attribute("state", String, "Invitation lifecycle state.", func() {
		Enum("pending", "accepted", "expired", "revoked")
	})
	Attribute("accepted_at", String, "When the invitation was accepted.", func() {
		Format(FormatDateTime)
	})
	Attribute("revoked_at", String, "When the invitation was revoked.", func() {
		Format(FormatDateTime)
	})
	Attribute("inviter_user_id", String, "Speakeasy user ID of the inviter, when known.")
	Attribute("role_slug", String, "WorkOS role slug assigned when the invite is accepted.")
	Attribute("expires_at", String, "When the invitation expires.", func() {
		Format(FormatDateTime)
	})
	Attribute("created_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Format(FormatDateTime)
	})

	Required("id", "email", "state", "created_at", "updated_at")
})

// OrganizationInvitationAccept is the public accept-flow view: enough to render copy and redirect,
// without WorkOS invitation IDs or audit timestamps.
var OrganizationInvitationAccept = Type("OrganizationInvitationAccept", func() {
	Attribute("email", String, "Invitee email address.")
	Attribute("state", String, "Invitation lifecycle state.", func() {
		Enum("pending", "accepted", "expired", "revoked")
	})
	Attribute("organization_name", String, "Speakeasy organization display name when the org is linked in Speakeasy; empty if unknown.")
	Attribute("accept_invitation_url", String, "URL to complete acceptance in WorkOS (may be empty when not actionable).")
	Required("email", "state", "organization_name", "accept_invitation_url")
})

// OrganizationUser is a row from organization_user_relationships joined with the users table.
var OrganizationUser = Type("OrganizationUser", func() {
	Attribute("id", String, "Speakeasy relationship row ID.")
	Attribute("organization_id", String, "Speakeasy organization ID.")
	Attribute("user_id", String, "Speakeasy user ID.")
	Attribute("name", String, "User display name.")
	Attribute("email", String, "User email address.")
	Attribute("photo_url", String, "User photo URL.")
	Attribute("workos_membership_id", String, "WorkOS organization membership ID when known.")
	Attribute("created_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Format(FormatDateTime)
	})
	Attribute("last_login", String, "Timestamp of the user's most recent login.", func() {
		Format(FormatDateTime)
	})

	Required("id", "organization_id", "user_id", "name", "email", "created_at", "updated_at")
})

var ListInvitesResult = Type("ListInvitesResult", func() {
	Required("invitations")
	Attribute("invitations", ArrayOf(OrganizationInvitation), "Pending invitations for the organization only; accepted, expired, and revoked invitations are omitted.")
})

var ListUsersResult = Type("ListUsersResult", func() {
	Required("users")
	Attribute("users", ArrayOf(OrganizationUser), "Users linked to the organization in Speakeasy.")
})

var CreatePortalSessionResult = Type("CreatePortalSessionResult", func() {
	Attribute("url", String, "URL for the webhook portal session.")
	Attribute("token", String, "Front-end token for the webhook portal session.")

	Required("url", "token")
})

var WorkOSSSOIntentOptions = Type("WorkOSSSOIntentOptions", func() {
	Attribute("bookmark_slug", String, "SSO bookmark slug to launch a specific app after authentication.")
	Attribute("provider_type", String, "SSO provider type to shortcut into a specific setup flow (e.g. OktaSAML, GoogleSAML).")
})

var WorkOSDomainVerificationIntentOptions = Type("WorkOSDomainVerificationIntentOptions", func() {
	Attribute("domain_name", String, "Domain name to verify.")
})

var WorkOSIntentOptions = Type("WorkOSIntentOptions", func() {
	Attribute("sso", WorkOSSSOIntentOptions, "SSO-specific intent options.")
	Attribute("domain_verification", WorkOSDomainVerificationIntentOptions, "Domain verification-specific intent options.")
})

var GenerateWorkOSAdminPortalLinkResult = Type("GenerateWorkOSAdminPortalLinkResult", func() {
	Attribute("url", String, "URL to the WorkOS Admin Portal flow.")

	Required("url")
})

var OnboardingStatusResult = Type("OnboardingStatusResult", func() {
	Attribute("sso_configured", Boolean, "Whether the organization has at least one active SSO connection in WorkOS.")
	Attribute("dsync_configured", Boolean, "Whether the organization has at least one linked directory sync in WorkOS.")
	Attribute("domain_verified", Boolean, "Whether the organization has at least one verified domain in WorkOS. Single sign-on cannot be set up until one is verified.")
	Attribute("verified_domains", ArrayOf(String), "Domains WorkOS has verified for the organization. Single sign-on only works for users on these domains.")

	Required("sso_configured", "dsync_configured", "domain_verified", "verified_domains")
})

var OnboardingHookEvent = Type("OnboardingHookEvent", func() {
	Attribute("time_unix_nano", String, "Event timestamp in nanoseconds since unix epoch. Stringified to preserve int64 precision.")
	Attribute("source", String, "Hook source: claude_code, cursor, or codex.")
	Attribute("tool_name", String, "Tool invoked by the hook, if any.")
	Attribute("event_name", String, "Hook event name (e.g. PreToolUse, SessionStart).")
	Attribute("project_slug", String, "Slug of the Speakeasy project that received the event.")
	Attribute("status", String, "Outcome status: allowed, blocked, failure, or pending.")
	Attribute("user_email", String, "Email of the user whose session produced the event, when present in hook attributes.")
	Attribute("chat_id", String, "Speakeasy chat/session ID that owns this event, when present.")

	Required("time_unix_nano", "source", "project_slug")
})

var SendEnterpriseAdminOnboardingEmailResult = Type("SendEnterpriseAdminOnboardingEmailResult", func() {
	Attribute("sent_count", Int, "Number of recipients the email was dispatched to.")
	Attribute("setup_link", String, "The setup link embedded in the dispatched email.")

	Required("sent_count", "setup_link")
})

var VerifyOnboardingHooksSetupResult = Type("VerifyOnboardingHooksSetupResult", func() {
	Attribute("events", ArrayOf(OnboardingHookEvent), "Recent hook events, newest first. Truncated to a server-defined limit.")
	Attribute("latest_unix_nano", String, "Highest time_unix_nano in this batch. Pass back as since_unix_nano on the next poll.")
	Attribute("total_count", Int, "Total events received with time_unix_nano greater than since_unix_nano. May exceed len(events) when truncated.")

	Required("events", "latest_unix_nano", "total_count")
})

var SetupTaskAssigneeInput = Type("SetupTaskAssigneeInput", func() {
	Description("Assignee selector. Exactly one of user_id or email must be present and non-empty.")
	Attribute("user_id", String, "Active organization member to assign. Mutually exclusive with email.")
	Attribute("email", String, "Email address to assign before membership exists. Mutually exclusive with user_id.", func() {
		Format(FormatEmail)
		MaxLength(constants.MaxEmailAddressLength)
		Example("person@example.com")
	})
})

var SetupTaskAssignee = Type("SetupTaskAssignee", func() {
	Attribute("user_id", String, "Resolved active organization member ID.")
	Attribute("email", String, "Assignee email address.")
	Attribute("name", String, "Resolved member display name.")
	Attribute("photo_url", String, "Resolved member photo URL.")
	Required("email")
})

var SetupTask = Type("SetupTask", func() {
	Attribute("key", String, "Stable code-owned task key.")
	Attribute("title", String, "Task title.")
	Attribute("description", String, "Task description.")
	Attribute("status", String, "Effective task status.", func() {
		Enum("todo", "in_progress", "awaiting_support", "done")
	})
	Attribute("completed_by_fact", Boolean, "Whether current organization facts force the effective status to done. This field is read-only.")
	Attribute("assignee", SetupTaskAssignee, "Current resolved user or email assignee.")
	Attribute("blocked_by", ArrayOf(String), "Incomplete prerequisite task keys.")
	Attribute("hidden", Boolean, "Whether a platform administrator hid the task.")
	Attribute("parent_key", String, "Key of the group this card sits under. Absent for a top-level card or a group.")
	Attribute("group", Boolean, "True for a group that nests cards. A group has no card of its own: it is hidden when every card under it is, done when every visible card is, and cannot be assigned or marked by hand.")
	Required("key", "title", "description", "status", "completed_by_fact", "blocked_by", "hidden", "group")
})

var ListSetupTasksResult = Type("ListSetupTasksResult", func() {
	Attribute("tasks", ArrayOf(SetupTask), "Setup tasks in catalog order. A group precedes the cards under it.")
	Required("tasks")
})

var ProjectGateway = Type("ProjectGateway", func() {
	Description("The selected project's gateway, or why it is not served.")
	Attribute("available", Boolean, "Whether the project is served a gateway.")
	Attribute("url", String, "The gateway's MCP URL. Set only when available.")
	Attribute("id", String, "The id the gateway's connections and connection attempts are recorded under. It names no stored gateway. Set only when available.", func() {
		Format(FormatUUID)
	})
	Attribute("user_session_issuer_id", String, "The organization's MCP sign-in the gateway signs people in through. Set only when available.", func() {
		Format(FormatUUID)
	})
	Attribute("unavailable_reason", String, "Why the gateway is not served. Set only when not available.", func() {
		Enum("no_organization_issuer", "multiple_organization_issuers", "custom_domain_only", "organization_disabled", "turned_off")
	})
	Required("available")
})

var OrganizationGateway = Type("OrganizationGateway", func() {
	Description("The active organization's gateway, or why it is not served.")
	Attribute("available", Boolean, "Whether the organization is served a gateway.")
	Attribute("url", String, "The gateway's MCP URL. Set only when available.")
	Attribute("unavailable_reason", String, "Why the gateway is not served. Set only when not available.", func() {
		Enum("no_organization_issuer", "multiple_organization_issuers", "custom_domain_only", "organization_disabled", "turned_off")
	})
	Required("available")
})
