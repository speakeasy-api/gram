package platformmcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	gen "github.com/speakeasy-api/gram/server/gen/device_profiles"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/urn"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

const deviceProfilesFeature = "device_profiles"

var (
	// errDeviceProfileConfirmationRequired marks a write sent without the
	// user's confirmation. Nothing was changed.
	errDeviceProfileConfirmationRequired = errors.New("device profile write needs confirmation")

	// errDeviceProfileInvalid marks an argument the caller can correct before
	// the management API is called.
	errDeviceProfileInvalid = errors.New("invalid device profile request")
)

// deviceProfilesManagement is the deviceProfiles management API. It stays
// the source of truth for authorization, validation and audit: every call
// runs against the caller's own auth context.
type deviceProfilesManagement interface {
	ListProfiles(ctx context.Context, payload *gen.ListProfilesPayload) (*gen.ListDeviceProfilesResult, error)
	GetProfile(ctx context.Context, payload *gen.GetProfilePayload) (*gen.DeviceProfile, error)
	CreateProfile(ctx context.Context, payload *gen.CreateProfilePayload) (*gen.DeviceProfile, error)
	UpdateProfile(ctx context.Context, payload *gen.UpdateProfilePayload) (*gen.DeviceProfile, error)
	DeleteProfile(ctx context.Context, payload *gen.DeleteProfilePayload) error
	ListRules(ctx context.Context, payload *gen.ListRulesPayload) (*gen.DeviceProfileRulesResult, error)
	ReplaceRules(ctx context.Context, payload *gen.ReplaceRulesPayload) (*gen.DeviceProfileRulesResult, error)
	CheckPerson(ctx context.Context, payload *gen.CheckPersonPayload) (*gen.CheckDeviceProfilePersonResult, error)
}

// DeviceProfilesService serves device config profiles and their rules to the
// Platform MCP through the management API, like the dashboard's Device Agent
// › Profiles page. Organization-scoped and external users only: the audit
// names a user.
type DeviceProfilesService struct {
	logger     *slog.Logger
	management deviceProfilesManagement
	db         *pgxpool.Pool
}

// NewDeviceProfilesService returns nil when a dependency is missing, so the
// tools are served as unavailable.
func NewDeviceProfilesService(logger *slog.Logger, management deviceProfilesManagement, db *pgxpool.Pool) *DeviceProfilesService {
	s := &DeviceProfilesService{logger: logger, management: management, db: db}
	if !s.valid() {
		return nil
	}
	return s
}

func (s *DeviceProfilesService) valid() bool {
	return s != nil && s.logger != nil && s.management != nil && s.db != nil
}

// scope checks that the request's auth context is the external caller's own
// and, for a write, loads the caller's email for the audit as the dashboard
// records it. The management API then authorizes the call itself.
func (s *DeviceProfilesService) scope(ctx context.Context, principal Principal, write bool) (context.Context, error) {
	if !s.valid() {
		return ctx, ErrUnavailable
	}
	auth, ok := contextvalues.GetAuthContext(ctx)
	if !ok || auth == nil || principal.UserID == "" || principal.OrganizationID == "" || auth.UserID != principal.UserID || auth.ActiveOrganizationID != principal.OrganizationID || principal.surface() != SurfacePlatformMCP {
		return ctx, ErrForbidden
	}
	if !write || auth.Email != nil {
		return ctx, nil
	}
	scoped := *auth
	user, err := usersrepo.New(s.db).GetUser(ctx, principal.UserID)
	switch {
	case err == nil:
		scoped.Email = &user.Email
	case !errors.Is(err, pgx.ErrNoRows):
		return ctx, fmt.Errorf("load device profile actor: %w", err)
	}
	return contextvalues.SetAuthContext(ctx, &scoped), nil
}

// DeviceProfileConfiguration is one typed configuration of a profile.
type DeviceProfileConfiguration struct {
	Type string         `json:"type" jsonschema:"inference_endpoint or hard_coded_config; a profile holds at most one of each"`
	Body map[string]any `json:"body" jsonschema:"the configuration. inference_endpoint: provider (bedrock, vertex or gateway), region, aws_profile, vertex_project_id, models {main, fast}, base_url. hard_coded_config: Claude Code settings with only the env and permissions keys"`
}

// DeviceProfileView is a profile as the tools return it.
type DeviceProfileView struct {
	ID             string                       `json:"id"`
	Name           string                       `json:"name"`
	Layer          string                       `json:"layer"`
	Harnesses      []string                     `json:"harnesses"`
	Configurations []DeviceProfileConfiguration `json:"configurations"`
	RuleCount      int                          `json:"rule_count"`
	// Version is what a later save or delete passes as expected_version.
	Version string `json:"version"`
}

type ListDeviceProfilesInput struct{}

type ListDeviceProfilesOutput struct {
	Profiles []DeviceProfileView `json:"profiles"`
}

type GetDeviceProfileInput struct {
	ProfileID string `json:"profile_id" jsonschema:"profile id, as list_device_profiles returns it"`
}

type SaveDeviceProfileInput struct {
	ProfileID       string                       `json:"profile_id,omitempty" jsonschema:"profile to replace; omit to create a new profile"`
	Name            string                       `json:"name" jsonschema:"profile name, unique in the organization"`
	Layer           string                       `json:"layer" jsonschema:"user writes the harness's user settings, which people can change; managed writes its managed settings, which people cannot override"`
	Harnesses       []string                     `json:"harnesses" jsonschema:"harnesses the profile configures; supported: claude_code"`
	Configurations  []DeviceProfileConfiguration `json:"configurations" jsonschema:"the profile's typed configurations, replacing any it had"`
	ExpectedVersion string                       `json:"expected_version,omitempty" jsonschema:"version from get_device_profile immediately before this write; required when profile_id is set, and omitted when creating"`
	Confirmed       bool                         `json:"confirmed" jsonschema:"set true only after the user confirms this exact profile"`
}

type DeviceProfileWriteOutput struct {
	Profile DeviceProfileView `json:"profile"`
}

type DeleteDeviceProfileInput struct {
	ProfileID       string `json:"profile_id" jsonschema:"profile to delete"`
	ExpectedVersion string `json:"expected_version" jsonschema:"version from get_device_profile immediately before this write"`
	Confirmed       bool   `json:"confirmed" jsonschema:"set true only after the user confirms deleting this exact profile"`
}

type DeleteDeviceProfileOutput struct {
	ProfileID string `json:"profile_id"`
	Deleted   bool   `json:"deleted"`
}

// DeviceProfileRuleView is one rule of the ordered list.
type DeviceProfileRuleView struct {
	Position     int    `json:"position"`
	PrincipalURN string `json:"principal_urn"`
	ProfileID    string `json:"profile_id"`
	ProfileName  string `json:"profile_name"`
}

// DeviceProfileRuleWarning is a problem with a rule. Warnings never block a
// save.
type DeviceProfileRuleWarning struct {
	Kind     string `json:"kind"`
	Position int    `json:"position"`
	Message  string `json:"message"`
}

type GetDeviceProfileRulesInput struct{}

type DeviceProfileRulesOutput struct {
	Rules    []DeviceProfileRuleView    `json:"rules"`
	Warnings []DeviceProfileRuleWarning `json:"warnings"`
	// Version is what set_device_profile_rules passes as expected_version.
	Version string `json:"version"`
}

// DeviceProfileRuleInput is one rule to save.
type DeviceProfileRuleInput struct {
	PrincipalURN string `json:"principal_urn" jsonschema:"audience: email:<address>, user:<id>, role:<urn>, a directory group or attribute as plugin assignments name them, or * for everyone"`
	ProfileID    string `json:"profile_id" jsonschema:"profile the audience receives"`
}

type SetDeviceProfileRulesInput struct {
	Rules           []DeviceProfileRuleInput `json:"rules" jsonschema:"the whole new list, top first; a higher rule wins"`
	ExpectedVersion string                   `json:"expected_version" jsonschema:"version from get_device_profile_rules immediately before this write"`
	Confirmed       bool                     `json:"confirmed" jsonschema:"set true only after the user confirms this exact ordered list"`
}

type CheckDeviceProfilePersonInput struct {
	Email string `json:"email" jsonschema:"the person's email address"`
}

// DeviceProfileValueSource is the rule and profile that set a value.
type DeviceProfileValueSource struct {
	Pointer      string `json:"pointer,omitempty"`
	Position     int    `json:"position"`
	PrincipalURN string `json:"principal_urn"`
	ProfileID    string `json:"profile_id"`
	ProfileName  string `json:"profile_name"`
}

// DeviceProfileResolution is what one harness receives at one layer.
type DeviceProfileResolution struct {
	Harness         string                     `json:"harness"`
	Layer           string                     `json:"layer"`
	Settings        map[string]any             `json:"settings"`
	Provenance      []DeviceProfileValueSource `json:"provenance"`
	OverriddenRules []DeviceProfileValueSource `json:"overridden_rules"`
}

type CheckDeviceProfilePersonOutput struct {
	Email       string                    `json:"email"`
	Resolutions []DeviceProfileResolution `json:"resolutions"`
}

// ListProfiles lists the organization's profiles.
func (s *DeviceProfilesService) ListProfiles(ctx context.Context, principal Principal, _ ListDeviceProfilesInput) (ListDeviceProfilesOutput, error) {
	ctx, err := s.scope(ctx, principal, false)
	if err != nil {
		return ListDeviceProfilesOutput{}, err
	}
	result, err := s.management.ListProfiles(ctx, &gen.ListProfilesPayload{ApikeyToken: nil, SessionToken: nil})
	if err != nil {
		return ListDeviceProfilesOutput{}, fmt.Errorf("list device profiles: %w", err)
	}
	out := ListDeviceProfilesOutput{Profiles: make([]DeviceProfileView, 0, len(result.Profiles))}
	for _, profile := range result.Profiles {
		out.Profiles = append(out.Profiles, deviceProfileView(profile))
	}
	return out, nil
}

// GetProfile reads one profile.
func (s *DeviceProfilesService) GetProfile(ctx context.Context, principal Principal, input GetDeviceProfileInput) (DeviceProfileView, error) {
	ctx, err := s.scope(ctx, principal, false)
	if err != nil {
		return DeviceProfileView{}, err
	}
	profileID, err := parseDeviceProfileID(input.ProfileID)
	if err != nil {
		return DeviceProfileView{}, err
	}
	profile, err := s.management.GetProfile(ctx, &gen.GetProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: profileID})
	if err != nil {
		return DeviceProfileView{}, fmt.Errorf("get device profile: %w", err)
	}
	return deviceProfileView(profile), nil
}

// SaveProfile creates a profile, or replaces the one named. The management
// API refuses an invalid configuration with a reason naming the field.
func (s *DeviceProfilesService) SaveProfile(ctx context.Context, principal Principal, input SaveDeviceProfileInput) (DeviceProfileWriteOutput, error) {
	ctx, err := s.scope(ctx, principal, true)
	if err != nil {
		return DeviceProfileWriteOutput{}, err
	}
	if !input.Confirmed {
		return DeviceProfileWriteOutput{}, errDeviceProfileConfirmationRequired
	}
	// JSON null decodes to a nil slice; only an explicit [] may clear them.
	if input.Configurations == nil {
		return DeviceProfileWriteOutput{}, fmt.Errorf("%w: configurations is required; send [] for a profile with none", errDeviceProfileInvalid)
	}
	configurations := make([]*gen.DeviceProfileConfiguration, 0, len(input.Configurations))
	for _, config := range input.Configurations {
		configurations = append(configurations, &gen.DeviceProfileConfiguration{Type: config.Type, Body: config.Body})
	}

	if strings.TrimSpace(input.ProfileID) == "" {
		// A version without a target means the caller meant to replace a
		// profile and lost its id; creating one instead would be a silent
		// wrong write.
		if strings.TrimSpace(input.ExpectedVersion) != "" {
			return DeviceProfileWriteOutput{}, fmt.Errorf("%w: profile_id is required with expected_version; omit both to create a profile", errDeviceProfileInvalid)
		}
		created, err := s.management.CreateProfile(ctx, &gen.CreateProfilePayload{
			ApikeyToken: nil, SessionToken: nil,
			Name: input.Name, Layer: input.Layer, Harnesses: input.Harnesses, Configurations: configurations,
		})
		if err != nil {
			return DeviceProfileWriteOutput{}, fmt.Errorf("create device profile: %w", err)
		}
		return DeviceProfileWriteOutput{Profile: deviceProfileView(created)}, nil
	}

	profileID, err := parseDeviceProfileID(input.ProfileID)
	if err != nil {
		return DeviceProfileWriteOutput{}, err
	}
	expected, err := requiredExpectedVersion(input.ExpectedVersion)
	if err != nil {
		return DeviceProfileWriteOutput{}, err
	}
	updated, err := s.management.UpdateProfile(ctx, &gen.UpdateProfilePayload{
		ApikeyToken: nil, SessionToken: nil, ID: profileID,
		Name: input.Name, Layer: input.Layer, Harnesses: input.Harnesses, Configurations: configurations,
		ExpectedVersion: &expected,
	})
	if err != nil {
		return DeviceProfileWriteOutput{}, fmt.Errorf("update device profile: %w", err)
	}
	return DeviceProfileWriteOutput{Profile: deviceProfileView(updated)}, nil
}

// DeleteProfile deletes a profile no rule applies.
func (s *DeviceProfilesService) DeleteProfile(ctx context.Context, principal Principal, input DeleteDeviceProfileInput) (DeleteDeviceProfileOutput, error) {
	ctx, err := s.scope(ctx, principal, true)
	if err != nil {
		return DeleteDeviceProfileOutput{}, err
	}
	if !input.Confirmed {
		return DeleteDeviceProfileOutput{}, errDeviceProfileConfirmationRequired
	}
	profileID, err := parseDeviceProfileID(input.ProfileID)
	if err != nil {
		return DeleteDeviceProfileOutput{}, err
	}
	expected, err := requiredExpectedVersion(input.ExpectedVersion)
	if err != nil {
		return DeleteDeviceProfileOutput{}, err
	}
	if err := s.management.DeleteProfile(ctx, &gen.DeleteProfilePayload{ApikeyToken: nil, SessionToken: nil, ID: profileID, ExpectedVersion: &expected}); err != nil {
		return DeleteDeviceProfileOutput{}, fmt.Errorf("delete device profile: %w", err)
	}
	return DeleteDeviceProfileOutput{ProfileID: profileID, Deleted: true}, nil
}

// GetRules reads the organization's ordered rule list and its warnings.
func (s *DeviceProfilesService) GetRules(ctx context.Context, principal Principal, _ GetDeviceProfileRulesInput) (DeviceProfileRulesOutput, error) {
	ctx, err := s.scope(ctx, principal, false)
	if err != nil {
		return DeviceProfileRulesOutput{}, err
	}
	result, err := s.management.ListRules(ctx, &gen.ListRulesPayload{ApikeyToken: nil, SessionToken: nil})
	if err != nil {
		return DeviceProfileRulesOutput{}, fmt.Errorf("list device profile rules: %w", err)
	}
	return deviceProfileRulesView(result), nil
}

// SetRules replaces the whole rule list and returns it with its warnings,
// including rules that contribute nothing.
func (s *DeviceProfilesService) SetRules(ctx context.Context, principal Principal, input SetDeviceProfileRulesInput) (DeviceProfileRulesOutput, error) {
	ctx, err := s.scope(ctx, principal, true)
	if err != nil {
		return DeviceProfileRulesOutput{}, err
	}
	if !input.Confirmed {
		return DeviceProfileRulesOutput{}, errDeviceProfileConfirmationRequired
	}
	expected, err := requiredExpectedVersion(input.ExpectedVersion)
	if err != nil {
		return DeviceProfileRulesOutput{}, err
	}
	// JSON null decodes to a nil slice; only an explicit [] may remove every rule.
	if input.Rules == nil {
		return DeviceProfileRulesOutput{}, fmt.Errorf("%w: rules is required; send [] to remove every rule", errDeviceProfileInvalid)
	}
	rules := make([]*gen.DeviceProfileRuleInput, 0, len(input.Rules))
	for _, rule := range input.Rules {
		rules = append(rules, &gen.DeviceProfileRuleInput{PrincipalUrn: rule.PrincipalURN, ProfileID: rule.ProfileID})
	}
	result, err := s.management.ReplaceRules(ctx, &gen.ReplaceRulesPayload{ApikeyToken: nil, SessionToken: nil, Rules: rules, ExpectedVersion: &expected})
	if err != nil {
		return DeviceProfileRulesOutput{}, fmt.Errorf("replace device profile rules: %w", err)
	}
	return deviceProfileRulesView(result), nil
}

// CheckPerson shows what a person's devices receive and why.
func (s *DeviceProfilesService) CheckPerson(ctx context.Context, principal Principal, input CheckDeviceProfilePersonInput) (CheckDeviceProfilePersonOutput, error) {
	ctx, err := s.scope(ctx, principal, false)
	if err != nil {
		return CheckDeviceProfilePersonOutput{}, err
	}
	email := conv.NormalizeEmail(input.Email)
	if !validDeviceProfileEmail(email) {
		return CheckDeviceProfilePersonOutput{}, fmt.Errorf("%w: email must be an email address", errDeviceProfileInvalid)
	}
	result, err := s.management.CheckPerson(ctx, &gen.CheckPersonPayload{ApikeyToken: nil, SessionToken: nil, Email: email})
	if err != nil {
		return CheckDeviceProfilePersonOutput{}, fmt.Errorf("check device profile person: %w", err)
	}
	out := CheckDeviceProfilePersonOutput{Email: result.Email, Resolutions: make([]DeviceProfileResolution, 0, len(result.Resolutions))}
	for _, resolution := range result.Resolutions {
		out.Resolutions = append(out.Resolutions, DeviceProfileResolution{
			Harness:         resolution.Harness,
			Layer:           resolution.Layer,
			Settings:        resolution.Settings,
			Provenance:      deviceProfileValueSources(resolution.Provenance),
			OverriddenRules: deviceProfileValueSources(resolution.OverriddenRules),
		})
	}
	return out, nil
}

// requiredExpectedVersion returns the version the caller read. The management
// API treats it as optional; the Platform MCP always sends one, so a write
// never lands on a state the user did not confirm.
func requiredExpectedVersion(raw string) (string, error) {
	expected := strings.TrimSpace(raw)
	if expected == "" {
		return "", fmt.Errorf("%w: expected_version is required", errDeviceProfileInvalid)
	}
	return expected, nil
}

// validDeviceProfileEmail reports whether email is one bare address that
// device delivery can also turn into a principal, so a bad address is invalid
// input here rather than an unexpected server error.
func validDeviceProfileEmail(email string) bool {
	parsed, err := mail.ParseAddress(email)
	if err != nil || parsed.Name != "" || parsed.Address != email {
		return false
	}
	_, err = urn.ParsePrincipal(string(urn.PrincipalTypeEmail) + ":" + email)
	return err == nil
}

func parseDeviceProfileID(raw string) (string, error) {
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil || id == uuid.Nil {
		return "", fmt.Errorf("%w: profile_id must be a profile id from list_device_profiles", errDeviceProfileInvalid)
	}
	return id.String(), nil
}

func deviceProfileView(profile *gen.DeviceProfile) DeviceProfileView {
	configurations := make([]DeviceProfileConfiguration, 0, len(profile.Configurations))
	for _, config := range profile.Configurations {
		configurations = append(configurations, DeviceProfileConfiguration{Type: config.Type, Body: config.Body})
	}
	return DeviceProfileView{
		ID:             profile.ID,
		Name:           profile.Name,
		Layer:          profile.Layer,
		Harnesses:      profile.Harnesses,
		Configurations: configurations,
		RuleCount:      profile.RuleCount,
		Version:        profile.Version,
	}
}

func deviceProfileRulesView(result *gen.DeviceProfileRulesResult) DeviceProfileRulesOutput {
	out := DeviceProfileRulesOutput{
		Rules:    make([]DeviceProfileRuleView, 0, len(result.Rules)),
		Warnings: make([]DeviceProfileRuleWarning, 0, len(result.Warnings)),
		Version:  result.Version,
	}
	for _, rule := range result.Rules {
		out.Rules = append(out.Rules, DeviceProfileRuleView{Position: rule.Position, PrincipalURN: rule.PrincipalUrn, ProfileID: rule.ProfileID, ProfileName: rule.ProfileName})
	}
	for _, warning := range result.Warnings {
		out.Warnings = append(out.Warnings, DeviceProfileRuleWarning{Kind: warning.Kind, Position: warning.Position, Message: warning.Message})
	}
	return out
}

func deviceProfileValueSources(sources []*gen.DeviceProfileValueSource) []DeviceProfileValueSource {
	out := make([]DeviceProfileValueSource, 0, len(sources))
	for _, source := range sources {
		pointer := ""
		if source.Pointer != nil {
			pointer = *source.Pointer
		}
		out = append(out, DeviceProfileValueSource{Pointer: pointer, Position: source.Position, PrincipalURN: source.PrincipalUrn, ProfileID: source.ProfileID, ProfileName: source.ProfileName})
	}
	return out
}
