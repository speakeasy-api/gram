package audit

import (
	"encoding/json"
	"fmt"
	"reflect"
)

type subjectType string

const (
	subjectTypeAPIKey                           subjectType = "api_key"
	subjectTypeAccessChallenge                  subjectType = "access_challenge"
	subjectTypeAccessMember                     subjectType = "access_member"
	subjectTypeAccessRole                       subjectType = "access_role"
	subjectTypeAccessGrant                      subjectType = "access_grant"
	subjectTypeAccessRequest                    subjectType = "access_request"
	subjectTypeAIIntegration                    subjectType = "ai_integration_config"
	subjectTypeAgent                            subjectType = "agent"
	subjectTypeAssistant                        subjectType = "assistant"
	subjectTypeAssistantMemory                  subjectType = "assistant_memory"
	subjectTypeAsset                            subjectType = "asset"
	subjectTypeAuthClient                       subjectType = "auth_client"
	subjectTypeAwsIamCredential                 subjectType = "aws_iam_credential"
	subjectTypeAwsKmsKey                        subjectType = "aws_kms_key"
	subjectTypeBillingMetadata                  subjectType = "billing_metadata"
	subjectTypeCatalogPromotion                 subjectType = "catalog_promotion"
	subjectTypeChatAnalysisSettings             subjectType = "chat_analysis_settings"
	subjectTypeChannelsAccess                   subjectType = "channels_access"
	subjectTypeChannelsSettings                 subjectType = "channels_settings"
	subjectTypeChatSession                      subjectType = "chat_session"
	subjectTypeCustomDomain                     subjectType = "custom_domain"
	subjectTypeDataEncryptionKey                subjectType = "data_encryption_key"
	subjectTypeDataExportRoute                  subjectType = "data_export_route"
	subjectTypeDeployment                       subjectType = "deployment"
	subjectTypeAiScanTarget                     subjectType = "device_agent_ai_scan_target"
	subjectTypeAIToolDecision                   subjectType = "ai_tool_decision"
	subjectTypeShadowMCPOfficialServer          subjectType = "shadow_mcp_official_server"
	subjectTypeDevice                           subjectType = "device"
	subjectTypeDeviceIntegration                subjectType = "device_integration_config"
	subjectTypeDeviceProfile                    subjectType = "device_profile"
	subjectTypeDeviceProfileRules               subjectType = "device_profile_rules"
	subjectTypeDirectoryReviewItem              subjectType = "directory_review_item"
	subjectTypeDirectoryReviewSettings          subjectType = "directory_review_settings"
	subjectTypeDirectoryRoleMapping             subjectType = "directory_role_mapping"
	subjectTypeEnvironment                      subjectType = "environment"
	subjectTypeGcpIamCredential                 subjectType = "gcp_iam_credential"
	subjectTypeGcpKmsKey                        subjectType = "gcp_kms_key"
	subjectTypeIdentityProviderConnection       subjectType = "identity_provider_connection"
	subjectTypeJsonWebKey                       subjectType = "json_web_key"
	subjectTypeJsonWebKeySet                    subjectType = "json_web_key_set"
	subjectTypeInternalSessionIssuer            subjectType = "internal_session_issuer"
	subjectTypeIssuanceSelectionProfile         subjectType = "issuance_selection_profile"
	subjectTypeKillswitchPrescription           subjectType = "killswitch_prescription"
	subjectTypeLiteLLMInstance                  subjectType = "litellm_instance"
	subjectTypeMcpApprovalRequest               subjectType = "mcp_approval_request"
	subjectTypeMcpEndpoint                      subjectType = "mcp_endpoint"
	subjectTypeMcpServer                        subjectType = "mcp_server"
	subjectTypeMemoryMemo                       subjectType = "memory_memo"
	subjectTypeMetaMcpServer                    subjectType = "meta_mcp_server"
	subjectTypeNetworkIngress                   subjectType = "network_ingress"
	subjectTypeOktaResourceConnection           subjectType = "okta_resource_connection"
	subjectTypeOktaServerSuggestion             subjectType = "okta_server_suggestion"
	subjectTypeOpenRouterAPIKey                 subjectType = "openrouter_api_key"
	subjectTypeOtelDestination                  subjectType = "otel_destination"
	subjectTypeOrganization                     subjectType = "organization"
	subjectTypeOrganizationEncryptionConfig     subjectType = "organization_encryption_config"
	subjectTypeOrganizationEncryptionTransition subjectType = "organization_encryption_transition"
	subjectTypeOrganizationInvite               subjectType = "organization_invitation"
	subjectTypePlatformMcpRegistration          subjectType = "platform_mcp_registration"
	subjectTypeTeamMemory                       subjectType = "team_memory"
	subjectTypeUnproxiedMcpServer               subjectType = "unproxied_mcp_server"
	subjectTypePlugin                           subjectType = "plugin"
	subjectTypeProject                          subjectType = "project"
	subjectTypeWidget                           subjectType = "widget"
	subjectTypeDashboard                        subjectType = "dashboard"
	subjectTypeRemoteMcpServer                  subjectType = "remote_mcp_server"
	subjectTypeRemoteMcpServerHeader            subjectType = "remote_mcp_server_header"
	subjectTypeRemoteSession                    subjectType = "remote_session"
	subjectTypeRemoteSessionClient              subjectType = "remote_session_client"
	subjectTypeRemoteSessionIssuer              subjectType = "remote_session_issuer"
	subjectTypeRiskExclusion                    subjectType = "risk_exclusion"
	subjectTypeRiskPolicy                       subjectType = "risk_policy"
	subjectTypeRiskResult                       subjectType = "risk_result"
	subjectTypeSessionQuarantine                subjectType = "session_quarantine"
	subjectTypeSigintSensor                     subjectType = "sigint_sensor"
	subjectTypeSigintSignal                     subjectType = "sigint_signal"
	subjectTypeSkill                            subjectType = "skill"
	subjectTypeSkillEfficacySettings            subjectType = "skill_efficacy_settings"
	subjectTypeSlackDirectoryConnection         subjectType = "slack_directory_connection"
	subjectTypeSlackDirectoryMembership         subjectType = "slack_directory_membership"
	subjectTypeSpendRule                        subjectType = "spend_rule"
	subjectTypeTemplate                         subjectType = "template"
	subjectTypeToolset                          subjectType = "toolset"
	subjectTypeTriggerInstance                  subjectType = "trigger_instance"
	subjectTypeTunneledMcpServer                subjectType = "tunneled_mcp_server"
	subjectTypeUserSession                      subjectType = "user_session"
	subjectTypeUserSessionClient                subjectType = "user_session_client"
	subjectTypeUserSessionConsent               subjectType = "user_session_consent"
	subjectTypeUserSessionIssuer                subjectType = "user_session_issuer"
	subjectTypeUserSessionIssuerCimdClient      subjectType = "user_session_issuer_cimd_client"
	subjectTypeVariation                        subjectType = "variation"
	// A machine an external issuer vouched for, named by that issuer and the
	// subject it asserted.
	subjectTypeWorkload subjectType = "workload"
	// The admitted subject, not the machine it admits: the row is the grant, so
	// it is audited under its own subject rather than under the issuer's.
	subjectTypeWorkloadAdmission       subjectType = "workload_admission"
	subjectTypeWorkloadDeviceJoinToken subjectType = "workload_device_join_token"
	subjectTypeWorkloadIssuer          subjectType = "workload_issuer"
)

// SubjectTypeWorkloadAdmission is the workload admission subject type, for the
// security log, which records these entries outside this package.
const SubjectTypeWorkloadAdmission = string(subjectTypeWorkloadAdmission)

// SubjectTypeWorkload is the workload subject type, for the security log,
// which records workload sign-ins outside this package.
const SubjectTypeWorkload = string(subjectTypeWorkload)

type Action string

// Category says which log an entry belongs to.
//
// Configuration entries are changes to the platform's configuration made by an
// organization's members or by the Speakeasy team. This package records them
// in audit_logs, and the audit log page shows them by default. Security entries
// record machine access and other security-relevant activity that is not a
// configuration decision. A runtime's own start and teardown are neither and
// are not recorded. The securityevent package records them in
// security_audit_logs. Both are delivered as webhooks, carrying their category,
// and both are visible to staff.
type Category string

const (
	CategoryConfiguration Category = "configuration"
	CategorySecurity      Category = "security"
)

func marshalAuditPayload(value any) ([]byte, error) {
	if value == nil {
		return nil, nil
	}
	rv := reflect.ValueOf(value)
	switch rv.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if rv.IsNil() {
			return nil, nil
		}
	default:
	}

	b, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("marshal audit payload: %w", err)
	}

	return b, nil
}
