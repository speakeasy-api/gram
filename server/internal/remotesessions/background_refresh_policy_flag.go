package remotesessions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/feature"
)

// backgroundRefreshFlagDistinctID keys the member refresh flags; each is
// targeted by a release condition with no properties.
const backgroundRefreshFlagDistinctID = "gram-server"

// BackgroundRefreshFlag is the member refresh flag environment reads, or ""
// when it reads none.
func BackgroundRefreshFlag(environment string) feature.Flag {
	switch environment {
	case "dev":
		return feature.FlagRemoteSessionMemberRefreshDev
	case "prod":
		return feature.FlagRemoteSessionMemberRefreshProd
	default:
		return ""
	}
}

// backgroundRefreshFlagPayload is the payload of a member refresh flag.
type backgroundRefreshFlagPayload struct {
	// RolloutAt is an RFC 3339 time: the earliest last use counted for a
	// grant not used since it was authorized.
	RolloutAt *string `json:"rollout_at"`
}

var errMissingRolloutAt = errors.New("rollout_at is missing or blank")

// FlagBackgroundRefreshPolicy reads the background refresh policy from one
// member refresh flag (see BackgroundRefreshFlag). Background passes read it
// once and apply that policy to everything the pass claims.
//
// The rule is on only while the flag is enabled with a payload holding a valid
// rollout_at. A disabled flag turns it off, as does an enabled flag whose
// payload is missing or invalid, which is logged as an error. When PostHog
// cannot decide the flag (it is unreachable, or the flag is missing from its
// definitions), the last policy read stays, so an outage neither starts nor
// stops the rule.
//
// Turning the flag off relies on PostHog local evaluation, which the server
// uses only when POSTHOG_PERSONAL_API_KEY is set (gram-infra sets it for dev
// and prod). There, a successful definitions poll (every minute) keeps a
// deactivated flag in the cached definitions, and it evaluates as disabled, so
// the next pass after that poll turns the rule off. Until a poll succeeds, the
// evaluation stays undecided and the last policy stays. Without a personal API
// key, remote evaluation reports a deactivated flag and a failed lookup alike,
// as undecided.
//
// A process logs "member background refresh turned on" and "... turned off"
// only when its policy changes, and reads the flag only when a pass runs: the
// worker when it claims refresh work, the gateway on each re-check sweep. To
// confirm a rollback, check only the processes that logged "turned on": each
// should log "turned off" once a definitions poll and a pass have run since
// the flag was deactivated (allow a few minutes for the gateway and up to an
// hour for the worker's refresh schedule). Restart only a process that logged
// "turned on" and not "turned off" after that; a process that never logged
// "turned on" is already off, and a restart starts with the rule off.
type FlagBackgroundRefreshPolicy struct {
	logger *slog.Logger
	flags  feature.Provider
	flag   feature.Flag

	mu     sync.Mutex
	policy BackgroundRefreshPolicy
}

// NewFlagBackgroundRefreshPolicy reads the policy from flag. A nil provider or
// an empty flag keeps the rule off.
func NewFlagBackgroundRefreshPolicy(logger *slog.Logger, flags feature.Provider, flag feature.Flag) *FlagBackgroundRefreshPolicy {
	return &FlagBackgroundRefreshPolicy{
		logger: logger.With(attr.SlogComponent("remote_session_refresh_policy")),
		flags:  flags,
		flag:   flag,
		mu:     sync.Mutex{},
		policy: BackgroundRefreshPolicy{RolloutAt: time.Time{}},
	}
}

// Current evaluates the flag and returns the policy in force.
func (s *FlagBackgroundRefreshPolicy) Current(ctx context.Context) BackgroundRefreshPolicy {
	if s == nil || s.flags == nil || s.flag == "" {
		return BackgroundRefreshPolicy{RolloutAt: time.Time{}}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if policy, ok := s.read(ctx); ok {
		if policy.RolloutAt != s.policy.RolloutAt {
			s.logger.InfoContext(ctx, describeBackgroundRefreshPolicy(policy))
		}
		s.policy = policy
	}
	return s.policy
}

// read reports false when the flag could not be decided, so the caller keeps
// the policy it has.
func (s *FlagBackgroundRefreshPolicy) read(ctx context.Context) (BackgroundRefreshPolicy, bool) {
	off := BackgroundRefreshPolicy{RolloutAt: time.Time{}}
	evaluation, raw, err := feature.EvaluateFlagPayload(ctx, s.flags, s.flag, backgroundRefreshFlagDistinctID, nil)
	if err != nil {
		s.logger.WarnContext(ctx, "read member background refresh flag; keeping the current policy", attr.SlogError(err))
		return off, false
	}
	switch evaluation {
	case feature.EvaluationDisabled:
		return off, true
	case feature.EvaluationEnabled:
	default:
		s.logger.WarnContext(ctx, "member background refresh flag is undecided; keeping the current policy")
		return off, false
	}
	policy, err := parseBackgroundRefreshFlagPayload(raw)
	if err != nil {
		s.logger.ErrorContext(ctx, "member background refresh flag is on with an invalid payload; turning the rule off", attr.SlogError(err))
		return off, true
	}
	return policy, true
}

func parseBackgroundRefreshFlagPayload(raw []byte) (BackgroundRefreshPolicy, error) {
	off := BackgroundRefreshPolicy{RolloutAt: time.Time{}}
	if raw == nil {
		return off, errMissingRolloutAt
	}
	var payload backgroundRefreshFlagPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return off, fmt.Errorf("decode payload: %w", err)
	}
	if payload.RolloutAt == nil || strings.TrimSpace(*payload.RolloutAt) == "" {
		return off, errMissingRolloutAt
	}
	return ParseBackgroundRefreshRolloutAt(*payload.RolloutAt)
}

func describeBackgroundRefreshPolicy(p BackgroundRefreshPolicy) string {
	if !p.Enabled() {
		return "member background refresh turned off"
	}
	return fmt.Sprintf("member background refresh turned on with rollout_at %s", p.RolloutAt.UTC().Format(time.RFC3339))
}
