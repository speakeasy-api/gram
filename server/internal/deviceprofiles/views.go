package deviceprofiles

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	gen "github.com/speakeasy-api/gram/server/gen/device_profiles"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// validatedConfiguration is a submitted configuration that passed
// validation, with the body as it will be stored.
type validatedConfiguration struct {
	typ  ConfigurationType
	body []byte
}

// profileInput is a validated create or update request.
type profileInput struct {
	name           string
	layer          Layer
	harnesses      []string
	configurations []validatedConfiguration
}

// validateProfileInput checks a submitted profile and returns it in stored
// form, or a bad request naming the problem.
func validateProfileInput(name string, layer string, harnesses []string, configurations []*gen.DeviceProfileConfiguration) (profileInput, error) {
	input := profileInput{name: strings.TrimSpace(name), layer: "", harnesses: nil, configurations: nil}
	if input.name == "" || utf8.RuneCountInString(input.name) > maxProfileNameLength {
		return profileInput{}, oops.E(oops.CodeBadRequest, nil, "name: must be 1 to %d characters", maxProfileNameLength)
	}

	parsedLayer, err := ParseLayer(layer)
	if err != nil {
		return profileInput{}, badRequest(err)
	}
	input.layer = parsedLayer

	if len(harnesses) == 0 {
		return profileInput{}, oops.E(oops.CodeBadRequest, nil, "harnesses: choose at least one harness")
	}
	for _, raw := range harnesses {
		harness, err := ParseHarness(raw)
		if err != nil {
			return profileInput{}, badRequest(err)
		}
		if !slices.Contains(input.harnesses, string(harness)) {
			input.harnesses = append(input.harnesses, string(harness))
		}
	}
	slices.Sort(input.harnesses)

	for _, submitted := range configurations {
		if submitted == nil {
			return profileInput{}, oops.E(oops.CodeBadRequest, nil, "configurations: an entry is empty")
		}
		typ := ConfigurationType(submitted.Type)
		if slices.ContainsFunc(input.configurations, func(c validatedConfiguration) bool { return c.typ == typ }) {
			return profileInput{}, oops.E(oops.CodeBadRequest, nil, "configurations: a profile holds at most one %s configuration", typ)
		}
		body, err := json.Marshal(submitted.Body)
		if err != nil {
			return profileInput{}, oops.E(oops.CodeBadRequest, err, "configurations: %s body is not valid JSON", typ)
		}
		if _, err := ParseConfiguration(typ, input.layer, body); err != nil {
			return profileInput{}, badRequest(err)
		}
		input.configurations = append(input.configurations, validatedConfiguration{typ: typ, body: body})
	}
	return input, nil
}

// badRequest turns a validation error into a client error whose message is
// the validation message.
func badRequest(err error) error {
	if validationErr, ok := errors.AsType[*ValidationError](err); ok {
		return oops.E(oops.CodeBadRequest, err, "%s", validationErr.Error())
	}
	return oops.E(oops.CodeBadRequest, err, "invalid device profile")
}

func (input profileInput) snapshot() *audit.DeviceProfileSnapshot {
	configurations := make([]audit.DeviceProfileConfigurationSnapshot, 0, len(input.configurations))
	for _, config := range input.configurations {
		configurations = append(configurations, audit.DeviceProfileConfigurationSnapshot{Type: string(config.typ), Body: config.body})
	}
	return &audit.DeviceProfileSnapshot{
		Name:           input.name,
		Layer:          string(input.layer),
		Harnesses:      input.harnesses,
		Configurations: configurations,
	}
}

func storedSnapshot(row repo.DeviceAgentProfile, rows []repo.DeviceAgentProfileConfiguration) *audit.DeviceProfileSnapshot {
	configurations := make([]audit.DeviceProfileConfigurationSnapshot, 0, len(rows))
	for _, config := range rows {
		configurations = append(configurations, audit.DeviceProfileConfigurationSnapshot{Type: config.Type, Body: config.Body})
	}
	return &audit.DeviceProfileSnapshot{
		Name:           row.Name,
		Layer:          row.Layer,
		Harnesses:      row.Harnesses,
		Configurations: configurations,
	}
}

func rulesSnapshot(rules []Rule) *audit.DeviceProfileRulesSnapshot {
	snapshot := &audit.DeviceProfileRulesSnapshot{Rules: make([]audit.DeviceProfileRuleSnapshot, 0, len(rules))}
	for _, rule := range rules {
		snapshot.Rules = append(snapshot.Rules, audit.DeviceProfileRuleSnapshot{
			Position:     rule.Position,
			PrincipalURN: rule.PrincipalURN,
			ProfileID:    rule.Profile.ID.String(),
			ProfileName:  rule.Profile.Name,
		})
	}
	return snapshot
}

func profileView(row repo.DeviceAgentProfile, configurations []repo.DeviceAgentProfileConfiguration, ruleCount int64) (*gen.DeviceProfile, error) {
	views := make([]*gen.DeviceProfileConfiguration, 0, len(configurations))
	for _, config := range configurations {
		var body map[string]any
		if err := json.Unmarshal(config.Body, &body); err != nil {
			return nil, fmt.Errorf("decode %s configuration %s: %w", config.Type, config.ID, err)
		}
		views = append(views, &gen.DeviceProfileConfiguration{Type: config.Type, Body: body})
	}
	return &gen.DeviceProfile{
		ID:             row.ID.String(),
		Name:           row.Name,
		Layer:          row.Layer,
		Harnesses:      row.Harnesses,
		Configurations: views,
		RuleCount:      int(ruleCount),
		CreatedAt:      row.CreatedAt.Time.Format(time.RFC3339),
		UpdatedAt:      row.UpdatedAt.Time.Format(time.RFC3339),
		Version:        profileVersion(row),
	}, nil
}

// profileVersion is a profile's version: its last change time to the
// microsecond. Saves set it from clock_timestamp() while holding the row
// lock, so it moves forward on every save.
func profileVersion(row repo.DeviceAgentProfile) string {
	return strconv.FormatInt(row.UpdatedAt.Time.UnixMicro(), 10)
}

// rulesVersion is the rule list's version, hashed from the live rules in
// order, or for an empty list from when it was last cleared. Every save
// inserts rules with new ids, so an earlier version never matches again.
func rulesVersion(row repo.GetRuleListVersionRow) string {
	hash := sha256.New()
	if row.LastClearedAt.Valid {
		_, _ = fmt.Fprintf(hash, "cleared=%d\n", row.LastClearedAt.Time.UnixMicro())
	}
	for _, id := range row.LiveRuleIds {
		_, _ = fmt.Fprintf(hash, "%s\n", id)
	}
	return hex.EncodeToString(hash.Sum(nil))[:rulesVersionLength]
}

// rulesVersionLength is how many hex digits of the hash a rule list version
// keeps: 128 bits, ample to tell versions of one list apart.
const rulesVersionLength = 32

func sourceView(source Source, pointer *string) *gen.DeviceProfileValueSource {
	return &gen.DeviceProfileValueSource{
		Pointer:      pointer,
		RuleID:       source.RuleID.String(),
		Position:     int(source.Position),
		PrincipalUrn: source.PrincipalURN,
		ProfileID:    source.ProfileID.String(),
		ProfileName:  source.ProfileName,
	}
}

func resolutionView(resolution Resolution) *gen.DeviceProfileResolution {
	provenance := make([]*gen.DeviceProfileValueSource, 0, len(resolution.Provenance))
	for _, pointer := range slices.Sorted(maps.Keys(resolution.Provenance)) {
		provenance = append(provenance, sourceView(resolution.Provenance[pointer], &pointer))
	}
	overridden := make([]*gen.DeviceProfileValueSource, 0, len(resolution.Overridden))
	for _, source := range resolution.Overridden {
		overridden = append(overridden, sourceView(source, nil))
	}
	return &gen.DeviceProfileResolution{
		Harness:         string(resolution.Harness),
		Layer:           string(resolution.Layer),
		Settings:        resolution.Settings,
		Provenance:      provenance,
		OverriddenRules: overridden,
	}
}
