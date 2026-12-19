package events

import (
	"encoding/json"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/outbox"
)

// AuditLogCreated is the event emitted after every audit log entry is written.
//
// Deprecated: use the subject-scoped events like ProjectV1 and DeploymentV1
var AuditLogCreated = outbox.NewEventDef[AuditLogCreatedPayloadV1](
	"audit_log.created",
	"An audit log entry was recorded",
)

var (
	AssistantConfigurationV1               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.assistant_configuration_event_v1", "Emitted when an assistant reasoning preference is configured")
	CatalogPromotionV1                     = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.catalog_promotion_event_v1", "Emitted when staff curate catalogue promotion candidates or retry setup documentation")
	AccessChallengeV1                      = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.access_challenge_event_v1", "Emitted when changes to access challenges are made")
	AIIntegrationV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.ai_integration_event_v1", "Emitted when changes to AI integration configs are made")
	AccessMemberV1                         = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.access_member_event_v1", "Emitted when changes to org members are made")
	AccessRoleV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.access_role_event_v1", "Emitted when changes to roles are made")
	AccessGrantV1                          = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.access_grant_event_v1", "Emitted when access grants are given, renewed or revoked")
	AgentV1                                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.agent_event_v1", "Emitted when changes to agents are made")
	APIKeyV1                               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.api_key_event_v1", "Emitted when changes to API keys are made")
	AssetV1                                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.asset_event_v1", "Emitted when changes to assets are made")
	AwsIamCredentialV1                     = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.aws_iam_credential_event_v1", "Emitted when changes to AWS IAM external credentials are made")
	AwsKmsKeyV1                            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.aws_kms_key_event_v1", "Emitted when changes to AWS KMS external keys are made")
	AssistantIdentityV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.assistant_identity_event_v1", "Emitted when workload identity is configured for an assistant")
	AssistantExecutionProfileV1            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.assistant_execution_profile_event_v1", "Emitted when the credentials an assistant's turns use to reach MCP servers are changed")
	AssistantRuntimeV1                     = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.assistant_runtime_event_v1", "Emitted when the runtime an assistant runs on is changed")
	AssistantToolCallV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.assistant_tool_call_event_v1", "Emitted when an assistant executes a tool call")
	AssistantWakeV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.assistant_wake_event_v1", "Emitted when an assistant wake is scheduled or canceled")
	BillingMetadataV1                      = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.billing_metadata_event_v1", "Emitted when changes to billing metadata are made")
	ChannelsV1                             = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.channels_event_v1", "Emitted when an organization changes whether Channels is available or changes a member's Channels participation")
	ChatAnalysisSettingsV1                 = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.chat_analysis_settings_event_v1", "Emitted when chat analysis settings are changed")
	ChatSessionV1                          = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.chat_session_event_v1", "Emitted when a chat session is accessed, moved to another harness, or exported as a handoff")
	CustomDomainV1                         = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.custom_domain_event_v1", "Emitted when changes to custom domains are made")
	DataExportRouteV1                      = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.data_export_route_event_v1", "Emitted when changes to data export routes are made")
	AiScanTargetV1                         = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.device_agent_ai_scan_target_event_v1", "Emitted when an organization changes the Shadow AI scan targets its device agents probe for")
	AIToolDecisionV1                       = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.ai_tool_decision_event_v1", "Emitted when an organization decides whether a detected AI tool may reach its MCP gateway")
	ShadowMCPOfficialServerV1              = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.shadow_mcp_official_server_event_v1", "Emitted when an organization adds, changes or removes the link from a Shadow MCP server to its official version")
	DeviceV1                               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.device_event_v1", "Emitted when a device is removed from an organization's fleet, by an admin or by expiry after it stopped reporting")
	DeviceIntegrationV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.device_integration_event_v1", "Emitted when changes to device integration configs are made")
	DeviceProfileV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.device_profile_event_v1", "Emitted when an organization changes its device profiles or the rules that assign them")
	DirectoryReviewItemV1                  = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.directory_review_item_event_v1", "Emitted when an admin approves, dismisses or opts out of a directory review decision")
	DirectoryReviewSettingsV1              = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.directory_review_settings_event_v1", "Emitted when an admin turns directory review emails on or off")
	DirectoryRoleMappingV1                 = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.directory_role_mapping_event_v1", "Emitted when changes to directory role mappings are made")
	DataEncryptionKeyV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.data_encryption_key_event_v1", "Emitted when an organization data encryption key is created or rotated")
	DeploymentV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.deployment_event_v1", "Emitted when changes to deployments are made")
	EnvironmentV1                          = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.environment_event_v1", "Emitted when changes to environments are made")
	GcpIamCredentialV1                     = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.gcp_iam_credential_event_v1", "Emitted when changes to GCP IAM external credentials are made")
	GcpKmsKeyV1                            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.gcp_kms_key_event_v1", "Emitted when changes to GCP KMS external keys are made")
	JsonWebKeyV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.json_web_key_event_v1", "Emitted when changes to published JSON Web Keys are made")
	IdentityProviderConnectionV1           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.identity_provider_connection_event_v1", "Emitted when an organization creates, verifies, annotates, or revokes an identity provider connection")
	JsonWebKeySetV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.json_web_key_set_event_v1", "Emitted when changes to JSON Web Key Sets are made")
	InternalSessionIssuerV1                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.internal_session_issuer_event_v1", "Emitted when an organization enables or disables its internal session issuer")
	KillswitchV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.killswitch_event_v1", "Emitted when killswitches are activated, changed, deactivated, or expire")
	LiteLLMInstanceV1                      = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.litellm_instance_event_v1", "Emitted when changes to LiteLLM instances are made")
	McpApprovalRequestV1                   = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.mcp_approval_request_event_v1", "Emitted when changes to MCP approval requests are made")
	McpCollectionV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.mcp_collection_event_v1", "Emitted when changes to MCP collections are made") // Deprecated: collections are gone and nothing emits this; it stays registered so the catalog keeps the event type.
	McpEndpointV1                          = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.mcp_endpoint_event_v1", "Emitted when changes to MCP endpoints are made")
	McpServerV1                            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.mcp_server_event_v1", "Emitted when changes to MCP servers are made")
	MetaMcpServerV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.meta_mcp_server_event_v1", "Emitted when changes to meta MCP servers or their memberships are made")
	ModelProviderKeyV1                     = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.model_provider_key_event_v1", "Emitted when changes to customer model provider keys are made")
	NetworkIngressV1                       = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.network_ingress_event_v1", "Emitted when changes to private network ingress desired state are made")
	OktaResourceConnectionV1               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.okta_resource_connection_event_v1", "Emitted when an organization confirms or resets a Cross App Access resource connection, or an exchange changes its observed result")
	OktaServerSuggestionV1                 = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.okta_server_suggestion_event_v1", "Emitted when an organization dismisses or restores an MCP server suggestion derived from its Okta applications")
	OpenRouterAPIKeyV1                     = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.openrouter_api_key_event_v1", "Emitted when changes to the organization's platform OpenRouter key are made")
	OrganizationHooksFailOpenV1            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_hooks_fail_open_event_v1", "Emitted when the organization's hooks fail-open setting is toggled")
	OrganizationAccessV1                   = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_access_event_v1", "Emitted when staff enable or disable organization access, or change its demo-access whitelisting")
	OrganizationBillingV1                  = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_billing_event_v1", "Emitted when the organization's billing state changes")
	OrganizationDeviceAgentConfigurationV1 = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_device_agent_configuration_event_v1", "Emitted when the organization's device-agent configuration is changed")
	OrganizationAccountTypeV1              = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_account_type_event_v1", "Emitted when staff apply organization account type policy, including same-tier repair")
	OrganizationEnterpriseTrialV1          = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_enterprise_trial_event_v1", "Emitted when the organization's enterprise trial is armed, started, extended, given a new end date, demoted, re-armed, or converted")
	OrganizationEncryptionConfigV1         = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_encryption_config_event_v1", "Emitted when an organization encryption key configuration is created, switched to another key, suspended or resumed")
	OrganizationInviteV1                   = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_invite_event_v1", "Emitted when changes to organization invites are made")
	OrganizationOnboardingV1               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_onboarding_event_v1", "Emitted when an organization's onboarding selection is saved")
	OrganizationProductFeatureV1           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_product_feature_event_v1", "Emitted when an organization product feature flag is toggled")
	OrganizationSetupTaskV1                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_setup_task_event_v1", "Emitted when an organization setup task is changed")
	OrganizationWebhooksV1                 = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.organization_webhooks_event_v1", "Emitted when changes to organization webhooks are made")
	OtelDestinationV1                      = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.otel_destination_event_v1", "Emitted when changes to OTEL destinations are made")
	OtelForwardingV1                       = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.otel_forwarding_event_v1", "Emitted when changes to OTEL forwarding configs are made")
	PlatformMcpRegistrationV1              = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.platform_mcp_registration_event_v1", "Emitted when Platform MCP catalog registrations converge private components") // Deprecated: the Platform MCP setup record is gone and nothing emits this; it stays registered so the catalog keeps the event type.
	PlatformMcpDiagnosticsV1               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.platform_mcp_diagnostics_event_v1", "Emitted when a Platform MCP diagnostic reads an individual subject's status")
	UnproxiedMcpServerV1                   = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.unproxied_mcp_server_event_v1", "Emitted when changes to unproxied MCP servers are made")
	PluginV1                               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.plugin_event_v1", "Emitted when changes to plugins are made")
	ProjectV1                              = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.project_event_v1", "Emitted when changes to projects are made")
	QueryV1                                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.query_event_v1", "Emitted when changes to saved queries are made") // Retired: saved queries were replaced by widgets; kept so the webhook contract keeps working.
	WidgetV1                               = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.widget_event_v1", "Emitted when changes to widgets are made")
	DashboardV1                            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.dashboard_event_v1", "Emitted when changes to dashboards are made")
	RemoteMcpServerV1                      = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.remote_mcp_server_event_v1", "Emitted when changes to remote MCP servers are made")
	RemoteMcpServerHeaderV1                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.remote_mcp_server_header_event_v1", "Emitted when changes to remote MCP server headers are made")
	AuthClientV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.auth_client_event_v1", "Emitted when changes to MCP auth clients or the servers offering them are made")
	IssuanceSelectionProfileV1             = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.issuance_selection_profile_event_v1", "Emitted when the credentials a headless caller's sessions use to reach MCP servers are configured")
	RemoteSessionClientV1                  = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.remote_session_client_event_v1", "Emitted when changes to Clients of Authorization Servers are made")
	RemoteSessionV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.remote_session_event_v1", "Emitted when changes to remote sessions are made")
	RemoteSessionIssuerV1                  = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.remote_session_issuer_event_v1", "Emitted when changes to Authorization Servers are made")
	RiskPolicyV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.risk_policy_event_v1", "Emitted when changes to risk policies are made")
	RiskExclusionV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.risk_exclusion_event_v1", "Emitted when changes to risk exclusions are made")
	RiskResultV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.risk_result_event_v1", "Emitted when a risk result's match is unmasked, its scanned payload is revealed, or it is dismissed or restored")
	AccessRuleV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.access_rule_event_v1", "Emitted when changes to access rules are made")
	AccessRequestV1                        = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.access_request_event_v1", "Emitted when changes to access requests are made")
	ShadowMCPAccessRuleV1                  = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.shadow_mcp_access_rule_event_v1", "Deprecated: use audit_log.access_rule_event_v1.")
	ShadowMCPApprovalV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.shadow_mcp_approval_event_v1", "Deprecated: use audit_log.access_request_event_v1.")
	SigintSensorV1                         = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.sigint_sensor_event_v1", "Emitted when changes to signals intelligence sensors are made")
	SigintSignalV1                         = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.sigint_signal_event_v1", "Emitted when changes to custom signals are made")
	SkillEfficacySettingsV1                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.skill_efficacy_settings_event_v1", "Emitted when skill efficacy sampling settings are changed")
	SkillV1                                = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.skill_event_v1", "Emitted when changes to skills are made")
	SpendRuleV1                            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.spend_rule_event_v1", "Emitted when changes to spend rules are made")
	TeamMemoryV1                           = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.team_memory_event_v1", "Emitted when a project's team memory is read or a memo is saved to it")
	TemplateV1                             = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.template_event_v1", "Emitted when changes to prompt templates are made")
	ToolsetV1                              = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.toolset_event_v1", "Emitted when changes to toolsets used by MCP servers are made")
	TunneledMcpServerV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.tunneled_mcp_server_event_v1", "Emitted when changes to tunneled MCP servers are made")
	TriggerInstanceV1                      = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.trigger_instance_event_v1", "Emitted when changes to assistant triggers are made")
	UserSessionClientV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.user_session_client_event_v1", "Emitted when changes to clients registered with MCP sign-in are made")
	UserSessionConsentV1                   = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.user_session_consent_event_v1", "Emitted when changes to user session consents are made")
	UserSessionV1                          = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.user_session_event_v1", "Emitted when changes to user sessions are made")
	UserSessionIssuerV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.user_session_issuer_event_v1", "Emitted when changes to MCP sign-in configurations are made")
	UserSessionIssuerCimdClientV1          = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.user_session_issuer_cimd_client_event_v1", "Emitted when the CIMD client URLs an MCP sign-in configuration admits are changed")
	VariationV1                            = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.variation_event_v1", "Emitted when changes to tool names and other properties are made")
	WorkloadV1                             = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.workload_event_v1", "Emitted when an admitted workload signs in to act for its assigned agent")
	WorkloadAdmissionV1                    = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.workload_admission_event_v1", "Emitted when a workload subject is admitted or withdrawn, which grants or revokes machine access")
	WorkloadIssuerV1                       = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.workload_issuer_event_v1", "Emitted when the external issuers an organization trusts to vouch for its workloads are changed")
	WorkloadDeviceJoinTokenV1              = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.workload_device_join_token_event_v1", "Emitted when a device join token is created or redeemed to enroll a device as a workload")
)

// AuditLogCreatedPayloadV1 is the webhook payload for audit_log.created events.
type AuditLogCreatedPayloadV1 struct {
	ID             uuid.UUID `json:"id"`
	OrganizationID string    `json:"organization_id"`

	ActorID     string `json:"actor_id"`
	ActorType   string `json:"actor_type"`
	Action      string `json:"action"`
	SubjectID   string `json:"subject_id"`
	SubjectType string `json:"subject_type"`

	// ActingSurface is how the change was made — a dashboard session, an API
	// key, Platform MCP, a project assistant — drawn from a closed server-side
	// set. Every record Speakeasy writes carries one, and 'unknown' means no surface
	// was identifiable rather than that the field was omitted.
	//
	// It is optional in the schema even so. This payload is published under 62
	// event types that consumers already validate against, and a newly required
	// property breaks every one of them; optional keeps the addition additive
	// while the value is in fact always sent.
	ActingSurface string `json:"acting_surface,omitzero"`

	// Category is what kind of event this is: "configuration" for a change to
	// the platform's configuration, "security" for machine access and other
	// security-relevant activity that is not a configuration decision.
	// Subscribers filter on it to separate the two. Optional in the schema for
	// the same reason as ActingSurface; every record Speakeasy writes carries
	// one.
	Category string `json:"category,omitzero"`

	ProjectID          uuid.NullUUID   `json:"project_id,omitzero"`
	ActorDisplayName   string          `json:"actor_display_name,omitzero"`
	ActorSlug          string          `json:"actor_slug,omitzero"`
	SubjectDisplayName string          `json:"subject_display_name,omitzero"`
	SubjectSlug        string          `json:"subject_slug,omitzero"`
	BeforeSnapshot     json.RawMessage `json:"before_snapshot,omitempty"`
	AfterSnapshot      json.RawMessage `json:"after_snapshot,omitempty"`
	Metadata           json.RawMessage `json:"metadata,omitempty"`

	// ActingClientID is the registered OAuth client the call authenticated as,
	// taken from its client record rather than any header the caller sent.
	// Omitted when the call carried no OAuth client.
	ActingClientID string `json:"acting_client_id,omitzero"`
}

var SlackDirectoryConnectionV1 = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.slack_directory_connection_event_v1", "An organization Slack workspace authorization changed or its directory was synced.")

var SlackIdentityMappingV1 = outbox.NewEventDef[AuditLogCreatedPayloadV1]("audit_log.slack_identity_mapping_event_v1", "An administrator confirmed or removed a Slack identity association.")
