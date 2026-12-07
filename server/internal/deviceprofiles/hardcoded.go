package deviceprofiles

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// HardCodedConfigKeys are the top-level Claude Code settings keys a hard
// coded config may set.
var HardCodedConfigKeys = []string{settingsEnvKey, settingsPermissions}

// CommandSettingsKeys are Claude Code settings keys whose values run
// commands on the device. A hard coded config never sets them; only the
// inference endpoint writes awsAuthRefresh and gcpAuthRefresh, in an exact
// shape.
var CommandSettingsKeys = []string{
	"apiKeyHelper",
	settingsAWSRefresh,
	"awsCredentialExport",
	settingsGCPRefresh,
	"hooks",
	"statusLine",
	"otelHeadersHelper",
}

// credentialEnv are environment variables that carry credentials. Profiles
// never carry keys: devices use their own sign-in.
var credentialEnv = []string{
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"ANTHROPIC_FOUNDRY_API_KEY",
	"AWS_ACCESS_KEY_ID",
	"AWS_SECRET_ACCESS_KEY",
	"AWS_SESSION_TOKEN",
	"AWS_BEARER_TOKEN_BEDROCK",
	"GOOGLE_APPLICATION_CREDENTIALS",
	// ANTHROPIC_CUSTOM_HEADERS adds headers to every model request, which is
	// how gateways usually take an API key.
	"ANTHROPIC_CUSTOM_HEADERS",
	// The AWS file locations would point devices at credentials or profiles
	// the admin chose instead of the device's own sign-in.
	"AWS_SHARED_CREDENTIALS_FILE",
	"AWS_CONFIG_FILE",
	// The OTLP exporter headers usually carry the telemetry collector's
	// API key.
	"OTEL_EXPORTER_OTLP_HEADERS",
	"OTEL_EXPORTER_OTLP_TRACES_HEADERS",
	"OTEL_EXPORTER_OTLP_METRICS_HEADERS",
	"OTEL_EXPORTER_OTLP_LOGS_HEADERS",
}

// deviceRefusedEnv are environment variables the device helper never writes
// (its claudeEnvDenied), because they change how processes load code, find
// binaries or trust TLS. Every layer refuses them.
// Refusing them here tells the admin at save time instead of leaving every
// device to reject the write.
var deviceRefusedEnv = []string{
	"NODE_OPTIONS",
	"NODE_PATH",
	"NODE_EXTRA_CA_CERTS",
	"NODE_TLS_REJECT_UNAUTHORIZED",
	"PATH",
	"BASH_ENV",
	"ENV",
	"SHELL",
	"ZDOTDIR",
	"PROMPT_COMMAND",
	"CLAUDE_CODE_SHELL_PREFIX",
	"CLAUDE_CODE_GIT_BASH_PATH",
	"HTTP_PROXY",
	"HTTPS_PROXY",
	"ALL_PROXY",
	"NO_PROXY",
	"FTP_PROXY",
	"SSL_CERT_FILE",
	"SSL_CERT_DIR",
	"REQUESTS_CA_BUNDLE",
	"CURL_CA_BUNDLE",
	"CLAUDE_CODE_CLIENT_CERT",
	"CLAUDE_CODE_CLIENT_KEY",
	"CLAUDE_CODE_CLIENT_KEY_PASSPHRASE",
	"PERL5OPT",
	"PERL5LIB",
	"PERLLIB",
	"RUBYOPT",
	"RUBYLIB",
}

// deviceRefusedEnvPrefixes are the variable families the device helper never
// writes: dynamic loader, git and Python interpreter settings.
var deviceRefusedEnvPrefixes = []string{"LD_", "DYLD_", "GIT_", "PYTHON"}

// envNamePattern is a portable environment variable name.
var envNamePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// HardCodedConfig is admin-authored Claude Code settings, limited to
// HardCodedConfigKeys.
type HardCodedConfig struct {
	// Env holds environment variables for the harness, by name.
	Env map[string]string

	// Permissions is Claude Code's permissions object, passed through as
	// authored. Claude Code owns its schema.
	Permissions map[string]any
}

var _ Configuration = (*HardCodedConfig)(nil)

// ParseHardCodedConfig decodes and validates a hard coded config body for a
// profile at layer. Every layer refuses keys that run commands, variables
// the inference endpoint manages, credentials and variables that change how
// programs load code or trust connections. The managed layer also holds env
// names and permissions to what the device helper accepts.
func ParseHardCodedConfig(body []byte, layer Layer) (*HardCodedConfig, error) {
	members, err := decodeObject(string(ConfigurationTypeHardCodedConfig), body)
	if err != nil {
		return nil, err
	}

	for _, key := range slices.Sorted(maps.Keys(members)) {
		switch {
		case slices.Contains(CommandSettingsKeys, key):
			return nil, invalidf(key, "%s runs a command on the device, so a profile cannot set it. To refresh cloud sign-in, use an Inference endpoint configuration", key)
		case !slices.Contains(HardCodedConfigKeys, key):
			return nil, invalidf(key, "unsupported key %q: Claude Code settings may set only %s", key, strings.Join(HardCodedConfigKeys, " and "))
		}
	}

	var config HardCodedConfig
	if raw, ok := members[settingsEnvKey]; ok {
		// Decoded through pointers so a null value is refused rather than
		// read as an empty string.
		var env map[string]*string
		if err := json.Unmarshal(raw, &env); err != nil || env == nil {
			return nil, invalidf(settingsEnvKey, "must be an object of variable names to string values")
		}
		config.Env = make(map[string]string, len(env))
		for _, name := range slices.Sorted(maps.Keys(env)) {
			if env[name] == nil {
				return nil, invalidf(settingsEnvKey+"."+name, "must be a string, not null")
			}
			if err := validateHardCodedEnv(name, *env[name], layer); err != nil {
				return nil, err
			}
			config.Env[name] = *env[name]
		}
	}
	if raw, ok := members[settingsPermissions]; ok {
		if err := json.Unmarshal(raw, &config.Permissions); err != nil || config.Permissions == nil {
			return nil, invalidf(settingsPermissions, "must be a JSON object")
		}
		if err := refuseNUL(settingsPermissions, config.Permissions); err != nil {
			return nil, err
		}
		if layer == LayerManaged {
			if err := validateManagedPermissions(config.Permissions); err != nil {
				return nil, err
			}
		}
	}
	return &config, nil
}

func validateHardCodedEnv(name string, value string, layer Layer) error {
	field := settingsEnvKey + "." + name
	upper := strings.ToUpper(name)
	switch {
	case !envNamePattern.MatchString(name):
		return invalidf(field, "%q is not a valid environment variable name", name)
	case isReservedEnv(upper):
		return invalidf(field, "%s is set by the Inference endpoint configuration. Set the provider, region or model there instead", name)
	case slices.Contains(credentialEnv, upper):
		return invalidf(field, "%s carries a credential, and profiles never carry credentials. Devices use their own sign-in", name)
	case slices.Contains(deviceRefusedEnv, upper) || slices.ContainsFunc(deviceRefusedEnvPrefixes, func(prefix string) bool {
		return strings.HasPrefix(upper, prefix)
	}):
		return invalidf(field, "%s changes how programs on the device load code or trust connections, so the device agent refuses it", name)
	case layer == LayerManaged && !isManagedEnvAllowed(name):
		return invalidf(field, "managed settings do not accept %s. Use a user-layer profile, or one of the variables the device agent allows in managed settings", name)
	}
	return validatePlainString(field, value, maxEnvValueBytes)
}

// Type implements Configuration.
func (HardCodedConfig) Type() ConfigurationType {
	return ConfigurationTypeHardCodedConfig
}

// Render implements Configuration.
func (c HardCodedConfig) Render(harness Harness) (Settings, error) {
	if harness != HarnessClaudeCode {
		return nil, fmt.Errorf("render hard coded config: unsupported harness %q", harness)
	}

	settings := Settings{}
	// Env merges variable by variable, so an empty env sets nothing and is
	// left out rather than reported as a contribution.
	if len(c.Env) > 0 {
		env := make(map[string]any, len(c.Env))
		for name, value := range c.Env {
			env[name] = value
		}
		settings[settingsEnvKey] = env
	}
	if c.Permissions != nil {
		settings[settingsPermissions] = c.Permissions
	}
	return settings, nil
}

// refuseNUL refuses a U+0000 anywhere in value's keys or strings. Postgres
// jsonb cannot store it, so such a body would pass validation and then fail
// to save.
func refuseNUL(field string, value any) error {
	segments, inKey, found := findNUL(value)
	if !found {
		return nil
	}
	// findNUL returns the path innermost first, so it is only built when
	// there is an error to report.
	slices.Reverse(segments)
	field += strings.Join(segments, "")
	if inKey {
		return invalidf(field, "has a key that contains a NUL character")
	}
	return invalidf(field, "contains a NUL character")
}

// findNUL reports whether value holds a U+0000, and where: the path segments
// to it, innermost first, and whether it is in an object key (the path then
// leads to that object).
func findNUL(value any) (segments []string, inKey bool, found bool) {
	switch v := value.(type) {
	case string:
		return nil, false, strings.ContainsRune(v, 0)
	case []any:
		for i, item := range v {
			if segments, inKey, found := findNUL(item); found {
				return append(segments, fmt.Sprintf("[%d]", i)), inKey, true
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if strings.ContainsRune(key, 0) {
				return nil, true, true
			}
			if segments, inKey, found := findNUL(v[key]); found {
				return append(segments, "."+key), inKey, true
			}
		}
	}
	return nil, false, false
}
