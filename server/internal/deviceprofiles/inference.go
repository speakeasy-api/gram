package deviceprofiles

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// InferenceProvider is where a harness sends model requests.
type InferenceProvider string

const (
	// InferenceProviderBedrock is Amazon Bedrock, signed in with the device's
	// AWS profile.
	InferenceProviderBedrock InferenceProvider = "bedrock"

	// InferenceProviderVertex is Google Vertex AI, signed in with the
	// device's Google Cloud application default credentials.
	InferenceProviderVertex InferenceProvider = "vertex"

	// InferenceProviderGateway is an organization's own Anthropic-compatible
	// gateway, reached at BaseURL.
	InferenceProviderGateway InferenceProvider = "gateway"
)

// Claude Code environment variables the inference endpoint renderer manages.
const (
	envUseBedrock         = "CLAUDE_CODE_USE_BEDROCK"
	envUseVertex          = "CLAUDE_CODE_USE_VERTEX"
	envAWSRegion          = "AWS_REGION"
	envAWSProfile         = "AWS_PROFILE"
	envVertexRegion       = "CLOUD_ML_REGION"
	envVertexProjectID    = "ANTHROPIC_VERTEX_PROJECT_ID"
	envModel              = "ANTHROPIC_MODEL"
	envSmallFastModel     = "ANTHROPIC_SMALL_FAST_MODEL"
	envBaseURL            = "ANTHROPIC_BASE_URL"
	envBedrockBaseURL     = "ANTHROPIC_BEDROCK_BASE_URL"
	envVertexBaseURL      = "ANTHROPIC_VERTEX_BASE_URL"
	envProviderSelected   = "1"
	settingsEnvKey        = "env"
	settingsPermissions   = "permissions"
	settingsAWSRefresh    = "awsAuthRefresh"
	settingsGCPRefresh    = "gcpAuthRefresh"
	gcpAuthRefreshCommand = "gcloud auth application-default login"
)

// ReservedEnv lists the Claude Code environment variables that only the
// inference endpoint configuration may set: the ones it renders, plus the
// neighbouring provider, model and endpoint switches that would contradict
// it. The hard coded config validator refuses all of them, so the two
// configuration types never write the same variable.
var ReservedEnv = []string{
	envUseBedrock,
	envUseVertex,
	"CLAUDE_CODE_USE_FOUNDRY",
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH",
	"CLAUDE_CODE_SKIP_VERTEX_AUTH",
	envAWSRegion,
	envAWSProfile,
	envVertexRegion,
	envVertexProjectID,
	envModel,
	envSmallFastModel,
	"ANTHROPIC_SMALL_FAST_MODEL_AWS_REGION",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	envBaseURL,
	envBedrockBaseURL,
	envVertexBaseURL,
	// The subagent model would route subagent requests to a model the
	// endpoint did not choose.
	"CLAUDE_CODE_SUBAGENT_MODEL",
	// The AWS SDK and Google Cloud libraries also read these, so a hard coded
	// config could otherwise redirect requests to another region or project.
	"AWS_DEFAULT_REGION",
	"GOOGLE_CLOUD_PROJECT",
}

// ReservedEnvPrefixes are the variable families only the inference endpoint
// may set: Claude Code's per-model Vertex AI region overrides, which would
// send some models to a different region than the endpoint names.
var ReservedEnvPrefixes = []string{"VERTEX_REGION_"}

const (
	// maxModelIDLength bounds a model id. Bedrock inference profile ARNs, the
	// longest real ids, are under 150 characters.
	maxModelIDLength = 256

	// maxBaseURLLength bounds an endpoint URL; it is the de facto URL limit
	// browsers and proxies accept.
	maxBaseURLLength = 2048

	// maxRegionLength bounds a cloud region. Real AWS regions and Google
	// Cloud locations are under 30 characters; the patterns alone would admit
	// a value longer than the device helper writes.
	maxRegionLength = 64

	// maxPort is the highest TCP port. url.Parse accepts larger numbers, but
	// Claude Code's URL parser refuses them.
	maxPort = 65535
)

var (
	// awsProfileNamePattern is the profile name shape the device helper
	// accepts in awsAuthRefresh. Keep it identical to the helper's check.
	awsProfileNamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

	// awsRegionPattern matches AWS region names such as us-east-1 and
	// ap-southeast-2.
	awsRegionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]{1,2}$`)

	// vertexRegionPattern matches Google Cloud locations such as us-east5,
	// europe-west1 and global.
	vertexRegionPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}[a-z0-9]$`)

	// gcpProjectIDPattern is Google Cloud's project id rule: 6 to 30
	// lowercase letters, digits or hyphens, starting with a letter and not
	// ending with a hyphen.
	gcpProjectIDPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

	// modelIDPattern admits Anthropic model ids, Bedrock model and inference
	// profile ids and ARNs, Vertex ids such as claude-sonnet-4@20250514, and
	// Claude Code suffixes such as [1m]. No whitespace or shell syntax.
	modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:/@\[\]-]+$`)
)

// InferenceEndpoint says where a harness sends model requests. Profiles never
// carry credentials: devices use the AWS or Google Cloud sign-in they
// already have, or reach a gateway that authenticates them itself.
type InferenceEndpoint struct {
	// Provider selects Bedrock, Vertex AI or a gateway.
	Provider InferenceProvider `json:"provider"`

	// Region is the AWS region for Bedrock or the Google Cloud location for
	// Vertex AI. Unused for a gateway.
	Region string `json:"region,omitempty"`

	// AWSProfile is the AWS profile name on devices, for Bedrock. When set,
	// Claude Code uses it and runs `aws sso login --profile <name>` when the
	// session expires.
	AWSProfile string `json:"aws_profile,omitempty"`

	// VertexProjectID is the Google Cloud project that serves Vertex AI.
	// Required for Vertex AI, unused otherwise.
	VertexProjectID string `json:"vertex_project_id,omitempty"`

	// Models overrides the harness's default models.
	Models InferenceModels `json:"models,omitzero"`

	// BaseURL is the gateway URL (required for a gateway), or a custom
	// Bedrock or Vertex AI endpoint (optional).
	BaseURL string `json:"base_url,omitempty"`
}

// InferenceModels names the models a harness uses. Empty fields keep the
// harness's default.
type InferenceModels struct {
	// Main is the model for normal requests.
	Main string `json:"main,omitempty"`

	// Fast is the small model for background requests.
	Fast string `json:"fast,omitempty"`
}

var _ Configuration = (*InferenceEndpoint)(nil)

// inferenceEndpointMembers and inferenceModelsMembers are the exact JSON
// member names of InferenceEndpoint and InferenceModels.
var (
	inferenceEndpointMembers = []string{"provider", "region", "aws_profile", "vertex_project_id", "models", "base_url"}
	inferenceModelsMembers   = []string{"main", "fast"}
)

// ParseInferenceEndpoint decodes and validates an inference endpoint body.
func ParseInferenceEndpoint(body []byte) (*InferenceEndpoint, error) {
	// Go's struct decoding matches names case-insensitively and merges
	// repeated objects, while jsonb keeps only the last of a repeated key. So
	// member names must be exact and unique, or the saved body could mean
	// something other than what was validated.
	members, err := decodeExactObject(string(ConfigurationTypeInferenceEndpoint), "", body, inferenceEndpointMembers)
	if err != nil {
		return nil, err
	}
	if models, ok := members["models"]; ok && !bytes.Equal(models, []byte("null")) {
		if _, err := decodeExactObject("models", "models.", models, inferenceModelsMembers); err != nil {
			return nil, err
		}
	}

	var endpoint InferenceEndpoint
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&endpoint); err != nil {
		return nil, invalidf(string(ConfigurationTypeInferenceEndpoint), "must be a JSON object with known fields: %v", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, invalidf(string(ConfigurationTypeInferenceEndpoint), "must be a single JSON object")
	}

	if err := endpoint.Validate(); err != nil {
		return nil, err
	}
	return &endpoint, nil
}

// Type implements Configuration.
func (InferenceEndpoint) Type() ConfigurationType {
	return ConfigurationTypeInferenceEndpoint
}

// Validate checks the fields each provider needs and refuses the ones it
// does not use.
func (e InferenceEndpoint) Validate() error {
	if len(e.Region) > maxRegionLength {
		return invalidf("region", "is longer than %d characters", maxRegionLength)
	}
	switch e.Provider {
	case InferenceProviderBedrock:
		if !awsRegionPattern.MatchString(e.Region) {
			return invalidf("region", "Bedrock needs an AWS region such as us-east-1, got %q", e.Region)
		}
		if e.AWSProfile != "" && (!awsProfileNamePattern.MatchString(e.AWSProfile) || strings.HasPrefix(e.AWSProfile, "-")) {
			return invalidf("aws_profile", "AWS profile names may use only letters, digits, '.', '_' and '-', up to 64 characters, and may not start with '-'")
		}
		if e.VertexProjectID != "" {
			return invalidf("vertex_project_id", "only Vertex AI uses a Google Cloud project")
		}
	case InferenceProviderVertex:
		if !vertexRegionPattern.MatchString(e.Region) {
			return invalidf("region", "Vertex AI needs a Google Cloud location such as us-east5 or global, got %q", e.Region)
		}
		if !gcpProjectIDPattern.MatchString(e.VertexProjectID) {
			return invalidf("vertex_project_id", "Vertex AI needs a Google Cloud project id: 6 to 30 lowercase letters, digits or hyphens")
		}
		if e.AWSProfile != "" {
			return invalidf("aws_profile", "only Bedrock uses an AWS profile")
		}
	case InferenceProviderGateway:
		if e.BaseURL == "" {
			return invalidf("base_url", "a gateway needs its base URL")
		}
		if e.Region != "" {
			return invalidf("region", "a gateway has no region")
		}
		if e.AWSProfile != "" {
			return invalidf("aws_profile", "only Bedrock uses an AWS profile")
		}
		if e.VertexProjectID != "" {
			return invalidf("vertex_project_id", "only Vertex AI uses a Google Cloud project")
		}
	default:
		return invalidf("provider", "unsupported provider %q: use bedrock, vertex or gateway", e.Provider)
	}

	if err := validateModelID("models.main", e.Models.Main); err != nil {
		return err
	}
	if err := validateModelID("models.fast", e.Models.Fast); err != nil {
		return err
	}
	if e.BaseURL != "" {
		if err := validateBaseURL(e.BaseURL); err != nil {
			return err
		}
	}
	return nil
}

func validateModelID(field string, id string) error {
	if id == "" {
		return nil
	}
	if len(id) > maxModelIDLength || !modelIDPattern.MatchString(id) {
		return invalidf(field, "model ids may use only letters, digits and . _ : / @ [ ] -, up to %d characters", maxModelIDLength)
	}
	return nil
}

func validateBaseURL(raw string) error {
	if len(raw) > maxBaseURLLength {
		return invalidf("base_url", "URL is longer than %d characters", maxBaseURLLength)
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return invalidf("base_url", "not a valid URL: %v", err)
	}
	if parsed.Scheme != "https" || parsed.Hostname() == "" {
		return invalidf("base_url", "must be an https URL with a host")
	}
	if port := parsed.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > maxPort {
			return invalidf("base_url", "port must be between 1 and %d", maxPort)
		}
	}
	if parsed.User != nil {
		return invalidf("base_url", "must not contain credentials; devices authenticate with their own sign-in")
	}
	// Checked on the raw string: url.Parse drops an empty "?" or "#", which
	// would still reach devices.
	if strings.ContainsAny(raw, "?#") || parsed.RawQuery != "" || parsed.ForceQuery || parsed.Fragment != "" {
		return invalidf("base_url", "must not have a query or fragment")
	}
	return nil
}

// AWSAuthRefreshCommand is the only awsAuthRefresh value Speakeasy writes:
// the device helper accepts exactly this shape.
func AWSAuthRefreshCommand(profile string) string {
	return "aws sso login --profile " + profile
}

// Render implements Configuration.
func (e InferenceEndpoint) Render(harness Harness) (Settings, error) {
	if harness != HarnessClaudeCode {
		return nil, fmt.Errorf("render inference endpoint: unsupported harness %q", harness)
	}

	env := map[string]any{}
	settings := Settings{}
	switch e.Provider {
	case InferenceProviderBedrock:
		env[envUseBedrock] = envProviderSelected
		env[envAWSRegion] = e.Region
		if e.AWSProfile != "" {
			env[envAWSProfile] = e.AWSProfile
			settings[settingsAWSRefresh] = AWSAuthRefreshCommand(e.AWSProfile)
		}
		if e.BaseURL != "" {
			env[envBedrockBaseURL] = e.BaseURL
		}
	case InferenceProviderVertex:
		env[envUseVertex] = envProviderSelected
		env[envVertexRegion] = e.Region
		env[envVertexProjectID] = e.VertexProjectID
		settings[settingsGCPRefresh] = gcpAuthRefreshCommand
		if e.BaseURL != "" {
			env[envVertexBaseURL] = e.BaseURL
		}
	case InferenceProviderGateway:
		env[envBaseURL] = e.BaseURL
	default:
		return nil, fmt.Errorf("render inference endpoint: unsupported provider %q", e.Provider)
	}

	if e.Models.Main != "" {
		env[envModel] = e.Models.Main
	}
	if e.Models.Fast != "" {
		env[envSmallFastModel] = e.Models.Fast
	}
	settings[settingsEnvKey] = env
	return settings, nil
}

// isReservedEnv reports whether only the inference endpoint may set name.
func isReservedEnv(name string) bool {
	return slices.Contains(ReservedEnv, name) || slices.ContainsFunc(ReservedEnvPrefixes, func(prefix string) bool {
		return strings.HasPrefix(name, prefix)
	})
}
