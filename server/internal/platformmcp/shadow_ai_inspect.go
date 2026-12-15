package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	accessgen "github.com/speakeasy-api/gram/server/gen/access"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// Use the authenticated access entry point: it rechecks live administration
// and derives the organization from the prepared actor, never from tool input.
type shadowAIDetectionUsersReader interface {
	ListAIDetectionUsers(context.Context, *accessgen.ListAIDetectionUsersPayload) (*accessgen.ListAIDetectionUsersResult, error)
}

var ErrShadowAINotFound = errors.New("platform mcp shadow ai detection not found")

type InspectShadowAIDetectionInput struct {
	TargetID   string `json:"target_id" jsonschema:"exact target_id returned by list_shadow_ai_inventory, not a display name"`
	AfterEmail string `json:"after_email,omitempty" jsonschema:"canonical email returned as next_cursor; omit to start"`
}

type ShadowAIDeviceEvidence struct {
	DeviceSerial      string   `json:"device_serial"`
	Signals           []string `json:"signals"`
	Versions          []string `json:"versions"`
	FirstSeen         string   `json:"first_seen"`
	LastSeen          string   `json:"last_seen"`
	EvidenceTruncated bool     `json:"evidence_truncated"`
}

type ShadowAIUserEvidence struct {
	UserEmail         string                   `json:"user_email"`
	DeviceCount       int64                    `json:"device_count"`
	Signals           []string                 `json:"signals"`
	Versions          []string                 `json:"versions"`
	FirstSeen         string                   `json:"first_seen"`
	LastSeen          string                   `json:"last_seen"`
	Devices           []ShadowAIDeviceEvidence `json:"devices"`
	DevicesTruncated  bool                     `json:"devices_truncated"`
	EvidenceTruncated bool                     `json:"evidence_truncated"`
}

type InspectShadowAIDetectionOutput struct {
	TargetID   string                 `json:"target_id"`
	Users      []ShadowAIUserEvidence `json:"users"`
	NextCursor *string                `json:"next_cursor,omitempty"`
}

const shadowAIInspectionPageSize = 10
const shadowAIInspectionDeviceLimit = 10
const shadowAIInspectionEvidenceLimit = 10
const shadowAIInspectionResultBytes = 64 << 10

func boundedShadowAIEvidence(values []string) ([]string, bool) {
	truncated := len(values) > shadowAIInspectionEvidenceLimit
	values = values[:min(len(values), shadowAIInspectionEvidenceLimit)]
	out := make([]string, 0, len(values))
	for _, value := range values {
		if len(value) > 128 {
			truncated = true
			value = strings.ToValidUTF8(value[:128], "")
		}
		out = append(out, value)
	}
	return out, truncated
}

func (s *ShadowAIService) InspectDetection(ctx context.Context, principal Principal, input InspectShadowAIDetectionInput) (InspectShadowAIDetectionOutput, error) {
	empty := InspectShadowAIDetectionOutput{TargetID: "", Users: nil, NextCursor: nil}
	if err := s.admit(ctx, principal); err != nil {
		return empty, err
	}
	targetID := strings.ToLower(strings.TrimSpace(input.TargetID))
	if targetID == "" || utf8.RuneCountInString(targetID) > 64 {
		return empty, ErrShadowAIInvalid
	}
	reader, ok := s.detections.(shadowAIDetectionUsersReader)
	if !ok {
		return empty, ErrShadowAIUnavailable
	}
	ctx, err := s.authorizer.PrepareExternalContext(ctx, principal)
	if err != nil {
		return empty, fmt.Errorf("prepare shadow ai inspection context: %w", err)
	}
	result, err := reader.ListAIDetectionUsers(ctx, &accessgen.ListAIDetectionUsersPayload{TargetID: targetID, AfterEmail: &input.AfterEmail, SessionToken: nil})
	if err != nil {
		if shareable, ok := errors.AsType[*oops.ShareableError](err); ok && shareable.Code == oops.CodeNotFound {
			return empty, ErrShadowAINotFound
		}
		return empty, fmt.Errorf("inspect shadow ai detection: %w", err)
	}
	if result == nil {
		return empty, ErrShadowAIUnavailable
	}
	out := InspectShadowAIDetectionOutput{TargetID: targetID, Users: []ShadowAIUserEvidence{}, NextCursor: result.NextCursor}
	for index, user := range result.Users {
		if user == nil {
			continue
		}
		signals, signalsTruncated := boundedShadowAIEvidence(user.Signals)
		versions, versionsTruncated := boundedShadowAIEvidence(user.Versions)
		entry := ShadowAIUserEvidence{
			UserEmail: user.UserEmail, DeviceCount: user.DeviceCount, Signals: signals, Versions: versions,
			FirstSeen: user.FirstSeen, LastSeen: user.LastSeen, Devices: []ShadowAIDeviceEvidence{},
			DevicesTruncated:  user.DevicesTruncated || len(user.Devices) > shadowAIInspectionDeviceLimit,
			EvidenceTruncated: signalsTruncated || versionsTruncated,
		}
		for _, device := range user.Devices[:min(len(user.Devices), shadowAIInspectionDeviceLimit)] {
			if device == nil {
				continue
			}
			signals, signalsTruncated := boundedShadowAIEvidence(device.Signals)
			versions, versionsTruncated := boundedShadowAIEvidence(device.Versions)
			entry.Devices = append(entry.Devices, ShadowAIDeviceEvidence{
				DeviceSerial: device.DeviceSerial, Signals: signals, Versions: versions,
				FirstSeen: device.FirstSeen, LastSeen: device.LastSeen, EvidenceTruncated: signalsTruncated || versionsTruncated,
			})
		}
		previousCursor := out.NextCursor
		// Budget continuation metadata too: a byte-limited prefix needs the
		// last included stable key, even when the repository page was final.
		if index < len(result.Users)-1 {
			next := user.UserEmail
			out.NextCursor = &next
		} else {
			out.NextCursor = result.NextCursor
		}
		out.Users = append(out.Users, entry)
		encoded, err := json.Marshal(out)
		if err != nil {
			return empty, fmt.Errorf("encode shadow ai inspection: %w", err)
		}
		// A single unusually escape-heavy device row must still make forward
		// progress: omit excess devices rather than returning a nonadvancing cursor.
		for len(encoded) > shadowAIInspectionResultBytes && len(out.Users) == 1 && len(out.Users[0].Devices) > 0 {
			out.Users[0].Devices = out.Users[0].Devices[:len(out.Users[0].Devices)-1]
			out.Users[0].DevicesTruncated = true
			encoded, err = json.Marshal(out)
			if err != nil {
				return empty, fmt.Errorf("encode shadow ai inspection: %w", err)
			}
		}
		if len(encoded) > shadowAIInspectionResultBytes {
			if len(out.Users) == 1 {
				return empty, ErrShadowAIUnavailable
			}
			out.Users = out.Users[:len(out.Users)-1]
			out.NextCursor = previousCursor
			break
		}
	}
	return out, nil
}
