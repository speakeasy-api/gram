package mcpskills

// Audience is who an MCP server serves its directly linked skills to.
type Audience string

const (
	// AudienceMembers serves live members of the owning organization only.
	// It is stored as NULL.
	AudienceMembers Audience = ""

	// AudienceAllUsers also serves every caller the server admits, such as
	// a public server's external end users who sign in through the
	// organization's own OAuth provider. It applies only while the server is
	// public; a private server serves members only whatever is stored.
	AudienceAllUsers Audience = "all_users"
)

// ParseAudience reports the audience a stored or requested value names, and
// false for a value no audience has.
func ParseAudience(value string) (Audience, bool) {
	switch a := Audience(value); a {
	case AudienceMembers, AudienceAllUsers:
		return a, true
	default:
		return AudienceMembers, false
	}
}
