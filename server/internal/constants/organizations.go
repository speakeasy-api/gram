package constants

// USSpeakeasyTeamOrganizationID is the speakeasy-team organization in the US
// production database. Other partitions and environments have no row with
// this ID, so only US-specific data and tooling defaults may use it. Staff
// behavior uses the configured staff organization (staff.Organization).
const USSpeakeasyTeamOrganizationID = "5a25158b-24dc-4d49-b03d-e85acfbea59c"

// MaxEnterpriseAdminOnboardingRecipients bounds one enterprise admin
// onboarding email request. Staff typically onboard a handful of customer
// administrators at once; 25 leaves headroom while bounding per-request
// outbound email and audience writes.
const MaxEnterpriseAdminOnboardingRecipients = 25

// MaxEmailAddressLength bounds a single email address per RFC 5321
// (64-byte local part + "@" + 255-byte domain).
const MaxEmailAddressLength = 320
