// authzgen copies everything below the package line into package authz, so
// the model and the evaluator share these names without importing each other.
// Keep this file free of imports and of anything only the registry needs.
package registry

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
