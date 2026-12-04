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

// MaxEmailAddressLength bounds a single bare mailbox to the RFC 5321 254-octet
// limit (256-octet forward path minus enclosing angle brackets). Every address
// is ASCII, so the byte and character limits agree.
const MaxEmailAddressLength = 254
