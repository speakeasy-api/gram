package productfeatures

import (
	"fmt"
	"time"

	"github.com/speakeasy-api/gram/server/internal/cache"
)

type Feature string

const (
	FeatureLogs           Feature = "logs"
	FeatureToolIOLogs     Feature = "tool_io_logs"
	FeatureSessionCapture Feature = "session_capture"
	// FeatureSessionPortability gates agent session portability: the device
	// agent's "continue this session in another harness" flow and the agent
	// service endpoints backing it (getSessionMeta, reportSessionMoved).
	// Sibling of FeatureSessionCapture — capture records sessions, portability
	// moves them.
	FeatureSessionPortability         Feature = "session_portability"
	FeatureAuthzChallengeLogging      Feature = "authz_challenge_logging"
	FeatureSSO                        Feature = "sso"
	FeatureSCIM                       Feature = "scim"
	FeatureHooksBrowserLogin          Feature = "hooks_browser_login"
	FeatureHooksFailOpen              Feature = "hooks_fail_open"
	FeatureSkills                     Feature = "skills"
	FeatureSkillCaptureMetadataOnly   Feature = "skill_capture_metadata_only"
	FeatureAIPlatformPushIntegrations Feature = "ai_platform_push_integrations"
	// FeaturePlatformMCP enables the organization-level Platform MCP capability,
	// including manual setup and authenticated MCP access.
	FeaturePlatformMCP Feature = "platform_mcp"

	// FeatureCustomerManagedEncryptionKeys gates the organization's ability to bring its
	// own cloud KMS keys: the external credentials Speakeasy uses to reach them and,
	// later, the keys themselves.
	FeatureCustomerManagedEncryptionKeys Feature = "customer_managed_encryption_keys"
	// FeatureNetworkIngress is the durable staff-managed entitlement for private
	// network ingress. It is never included in default bundles or demo seed data.
	FeatureNetworkIngress Feature = "network_ingress"
	// FeatureSignalsIntelligence gates signals intelligence configuration access.
	FeatureSignalsIntelligence Feature = "signals_intelligence"
	// FeatureOrganizationGatewayDisabled turns the organization gateway off:
	// while set, every gateway route answers 404. Unconfigured organizations
	// also default off; a soft-deleted flag records explicit opt-in.
	FeatureOrganizationGatewayDisabled Feature = "organization_gateway_disabled"
	// FeatureCodeMode is the staff-managed entitlement for gateway Code Mode.
	// Code Mode runs customer Python on Speakeasy-operated runners, so it is
	// enabled per organization rather than for every organization on a
	// deployment with the runtime configured. Without it, Code Mode gateways
	// serve Progressive discovery.
	FeatureCodeMode Feature = "code_mode"
	// FeaturePublicSecretServersBlocked stops anonymous callers of public MCP
	// servers from running tools with the organization's stored secrets. While
	// set, a server that uses stored secrets cannot be made public, and one that
	// is already public refuses anonymous tool calls and resource reads.
	// Unconfigured organizations default to blocked; a soft-deleted flag
	// records an administrator's explicit choice to allow it. Organizations
	// that existed before the setting shipped were recorded as allowed.
	FeaturePublicSecretServersBlocked Feature = "public_secret_servers_blocked"
)

// onWhenUnconfigured reports whether f reads as enabled for an organization
// that has never had a row for it. For these features only a soft-deleted
// row reads as disabled, so turning one off records that choice.
func (f Feature) onWhenUnconfigured() bool {
	switch f {
	case FeatureOrganizationGatewayDisabled, FeaturePublicSecretServersBlocked:
		return true
	default:
		return false
	}
}

// OrganizationAdminsOnly reports whether only the organization's own
// administrators may change f. These settings record a customer's security
// choice, so staff tools read them but must refuse to write them.
func (f Feature) OrganizationAdminsOnly() bool {
	return f == FeaturePublicSecretServersBlocked
}

// isRetiredFeature reports whether feature names a removed flag whose stored
// rows may remain but must not be written again.
func isRetiredFeature(f Feature) bool {
	switch f {
	case "automatic-role-distribution", "provider_setup",
		"remote_session_auto_refresh", "remote_session_auto_refresh_enforced",
		"upstream_auth_enforced":
		return true
	default:
		return false
	}
}

// RequiresPlatformAdmin reports whether toggling f through productFeatures.set
// requires a platform admin in addition to org:admin on the target
// organization. The org-settable cases are the toggles organization admins
// manage themselves through the dashboard's organization settings (Logs,
// Skills content upload, Platform MCP access, the
// organization gateway, public servers with stored secrets); every
// other settable feature is a staff-managed entitlement, and features missing
// a case fail closed so a new feature cannot silently become self-serve.
func (f Feature) RequiresPlatformAdmin() bool {
	switch f {
	case FeatureLogs,
		FeatureToolIOLogs,
		FeatureSessionCapture,
		FeatureHooksBrowserLogin,
		FeatureHooksFailOpen,
		FeatureSkillCaptureMetadataOnly,
		FeaturePlatformMCP,
		FeatureOrganizationGatewayDisabled,
		FeaturePublicSecretServersBlocked:
		return false
	default:
		return true
	}
}

type FeatureCache struct {
	OrganizationID string
	Feature        Feature
	Enabled        bool
}

var _ cache.CacheableObject[FeatureCache] = (*FeatureCache)(nil)

func (f FeatureCache) CacheKey() string {
	return FeatureCacheKey(f.OrganizationID, f.Feature)
}

func FeatureCacheKey(organizationID string, feature Feature) string {
	if feature == FeatureOrganizationGatewayDisabled {
		return fmt.Sprintf("feature:v2:%s:%s", organizationID, string(feature))
	}
	return fmt.Sprintf("feature:%s:%s", organizationID, string(feature))
}

func (f FeatureCache) TTL() time.Duration {
	return 15 * time.Minute
}
