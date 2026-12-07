// Code generated from registry/roles.go by authzgen. DO NOT EDIT.
// Regenerate with `mise run gen:authz`.

package authz

// The names of the built-in roles, and the value that stands for every
// resource in a selector.
const (
	SystemRoleAdmin  = "admin"
	SystemRoleMember = "member"
	WildcardResource = "*"
)

// The names of the API key presets: the grants a new key starts from. Each is
// a chosen baseline for keys with that legacy transport scope, not a copy of
// everything the transport scope reaches; definitions.go says what each
// preset leaves out.
const (
	APIKeyPresetConsumer = "consumer"
	APIKeyPresetProducer = "producer"
	APIKeyPresetHooks    = "hooks"
)
