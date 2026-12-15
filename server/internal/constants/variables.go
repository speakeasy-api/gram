package constants

import "regexp"

const (
	// VariableNamePattern is the grammar for a variable name that a deployment
	// or an MCP server configuration stores: the OpenAPI component key
	// character set (letters, digits, dot, dash and underscore). Each character
	// is valid in an HTTP header name, and none is special to a shell, JSON or
	// TOML. Deployed names join a source slug and a security scheme key, so
	// they run longer than a typical environment variable name; 255
	// characters leaves room for both.
	VariableNamePattern = `^[A-Za-z0-9_.-]{1,255}$`

	// VariableNameMaxLength is the length bound in VariableNamePattern.
	VariableNameMaxLength = 255

	// VariableNameMessage describes VariableNamePattern in user-facing errors.
	VariableNameMessage = "must contain only letters, digits, dots, dashes and underscores, and be 1 to 255 characters"
)

// VariableNamePatternRE is the compiled VariableNamePattern.
var VariableNamePatternRE = regexp.MustCompile(VariableNamePattern)
