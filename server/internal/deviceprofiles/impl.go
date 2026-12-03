package deviceprofiles

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/device_profiles"
	srv "github.com/speakeasy-api/gram/server/gen/http/device_profiles/server"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deviceprofiles/repo"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/plugins"
	"github.com/speakeasy-api/gram/server/internal/plugins/assignments"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// maxProfileNameLength bounds a profile name. Names label cards and
	// table rows in the dashboard; 100 characters is well past readable.
	maxProfileNameLength = 100

	// maxRules bounds an organization's rule list. Each device check-in
	// resolves the rules that match its person, and real lists are a
	// handful of audiences; 200 leaves room without unbounded work per poll.
	maxRules = 200
)

// Service implements the deviceProfiles management API.
type Service struct {
	tracer trace.Tracer
	logger *slog.Logger
	db     *pgxpool.Pool
	auth   *auth.Auth
	authz  *authz.Engine
	audit  *audit.Logger
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

// NewService builds the deviceProfiles service.
func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessions *sessions.Manager,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
) *Service {
	logger = logger.With(attr.SlogComponent("deviceprofiles"))
	return &Service{
		tracer: tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/deviceprofiles"),
		logger: logger,
		db:     db,
		auth:   auth.New(logger, db, sessions, authzEngine),
		authz:  authzEngine,
		audit:  auditLogger,
	}
}

// Attach mounts the service's endpoints.
func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	server := srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, nil)
	server.Use(refuseEmptyExpectedVersion(service.logger))
	srv.Mount(mux, server)
}

// refuseEmptyExpectedVersion refuses a request whose expected_version query
// parameter is present but empty. The generated decoder reads an empty value
// as no precondition, which would let a stale delete through.
func refuseEmptyExpectedVersion(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return oops.ErrHandle(logger, func(w http.ResponseWriter, r *http.Request) error {
			if values, ok := r.URL.Query()["expected_version"]; ok && slices.Contains(values, "") {
				return oops.E(oops.CodeBadRequest, nil, "expected_version is empty: pass the version you read, or leave it out")
			}
			next.ServeHTTP(w, r)
			return nil
		})
	}
}

// APIKeyAuth implements gen.Auther.
func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	return s.auth.Authorize(ctx, key, schema)
}

func (s *Service) requireOrgRead(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Read()); err != nil {
		return nil, err
	}
	// Legacy API keys skip grant checks and may be bound to one project, so
	// they cannot read organization-wide profiles and audiences.
	if authz.IsLegacyAPIKey(ctx) {
		return nil, oops.E(oops.CodeForbidden, nil, "device profiles need a signed-in user or a principal API key").LogWarn(ctx, s.logger)
	}
	return authCtx, nil
}

// beginSnapshot starts a read-only repeatable-read transaction, so a read
// that takes several statements sees one version of everything.
func (s *Service) beginSnapshot(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, DeferrableMode: pgx.NotDeferrable, BeginQuery: "", CommitQuery: ""})
	if err != nil {
		return nil, fmt.Errorf("begin device profiles snapshot: %w", err)
	}
	return tx, nil
}

func (s *Service) requireOrgAdminMutation(ctx context.Context) (*contextvalues.AuthContext, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	if err := s.authz.RequireOrgAdminMutation(ctx, authCtx.ActiveOrganizationID); err != nil {
		return nil, err
	}
	return authCtx, nil
}

func actorOf(authCtx *contextvalues.AuthContext) urn.Principal {
	return urn.NewPrincipal(urn.PrincipalTypeUser, authCtx.UserID)
}

// ListProfiles implements gen.Service.
func (s *Service) ListProfiles(ctx context.Context, _ *gen.ListProfilesPayload) (*gen.ListDeviceProfilesResult, error) {
	authCtx, err := s.requireOrgRead(ctx)
	if err != nil {
		return nil, err
	}
	organizationID := authCtx.ActiveOrganizationID
	dbtx, err := s.beginSnapshot(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin device profiles read").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	rows, err := queries.ListProfiles(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list device profiles").LogError(ctx, s.logger)
	}
	profileIDs := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		profileIDs = append(profileIDs, row.ID)
	}
	configurations, err := loadConfigurations(ctx, dbtx, organizationID, profileIDs)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list device profile configurations").LogError(ctx, s.logger)
	}
	counts, err := queries.CountRulesByProfile(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count device profile rules").LogError(ctx, s.logger)
	}
	ruleCounts := make(map[uuid.UUID]int64, len(counts))
	for _, count := range counts {
		ruleCounts[count.ProfileID] = count.RuleCount
	}

	profiles := make([]*gen.DeviceProfile, 0, len(rows))
	for _, row := range rows {
		view, err := profileView(row, configurations[row.ID], ruleCounts[row.ID])
		if err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "build device profile view").LogError(ctx, s.logger)
		}
		profiles = append(profiles, view)
	}
	return &gen.ListDeviceProfilesResult{Profiles: profiles}, nil
}

// GetProfile implements gen.Service.
func (s *Service) GetProfile(ctx context.Context, payload *gen.GetProfilePayload) (*gen.DeviceProfile, error) {
	authCtx, err := s.requireOrgRead(ctx)
	if err != nil {
		return nil, err
	}
	profileID, err := parseProfileID(payload.ID)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.beginSnapshot(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin device profile read").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	return s.describeProfile(ctx, dbtx, authCtx.ActiveOrganizationID, profileID)
}

// describeProfile loads one live profile and builds its view.
func (s *Service) describeProfile(ctx context.Context, db repo.DBTX, organizationID string, profileID uuid.UUID) (*gen.DeviceProfile, error) {
	queries := repo.New(db)

	row, err := queries.GetProfile(ctx, repo.GetProfileParams{OrganizationID: organizationID, ID: profileID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "get device profile").LogError(ctx, s.logger)
	}
	configurations, err := loadConfigurations(ctx, db, organizationID, []uuid.UUID{profileID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list device profile configurations").LogError(ctx, s.logger)
	}
	ruleCount, err := queries.CountRulesForProfile(ctx, repo.CountRulesForProfileParams{OrganizationID: organizationID, ProfileID: profileID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "count device profile rules").LogError(ctx, s.logger)
	}

	view, err := profileView(row, configurations[profileID], ruleCount)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "build device profile view").LogError(ctx, s.logger)
	}
	return view, nil
}

// CreateProfile implements gen.Service.
func (s *Service) CreateProfile(ctx context.Context, payload *gen.CreateProfilePayload) (*gen.DeviceProfile, error) {
	authCtx, err := s.requireOrgAdminMutation(ctx)
	if err != nil {
		return nil, err
	}
	organizationID := authCtx.ActiveOrganizationID

	input, err := validateProfileInput(payload.Name, payload.Layer, payload.Harnesses, payload.Configurations)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin device profile create").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	row, err := queries.CreateProfile(ctx, repo.CreateProfileParams{
		OrganizationID: organizationID,
		Name:           input.name,
		Layer:          string(input.layer),
		Harnesses:      input.harnesses,
	})
	if err != nil {
		return nil, s.profileWriteError(ctx, err, input.name)
	}
	if err := createConfigurations(ctx, queries, organizationID, row.ID, input.configurations); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create device profile configurations").LogError(ctx, s.logger)
	}

	if err := s.audit.LogDeviceProfileCreate(ctx, dbtx, audit.LogDeviceProfileCreateEvent{
		OrganizationID:             organizationID,
		Actor:                      actorOf(authCtx),
		ActorDisplayName:           authCtx.Email,
		ActorSlug:                  nil,
		DeviceProfileURN:           urn.NewDeviceProfile(row.ID),
		ProfileName:                row.Name,
		DeviceProfileSnapshotAfter: input.snapshot(),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log device profile create").LogError(ctx, s.logger)
	}

	view, err := s.describeProfile(ctx, dbtx, organizationID, row.ID)
	if err != nil {
		return nil, err
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit device profile create").LogError(ctx, s.logger)
	}
	return view, nil
}

// UpdateProfile implements gen.Service.
func (s *Service) UpdateProfile(ctx context.Context, payload *gen.UpdateProfilePayload) (*gen.DeviceProfile, error) {
	authCtx, err := s.requireOrgAdminMutation(ctx)
	if err != nil {
		return nil, err
	}
	organizationID := authCtx.ActiveOrganizationID

	profileID, err := parseProfileID(payload.ID)
	if err != nil {
		return nil, err
	}
	input, err := validateProfileInput(payload.Name, payload.Layer, payload.Harnesses, payload.Configurations)
	if err != nil {
		return nil, err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin device profile update").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	// Locking the profile row first serializes saves and deletes of one
	// profile, so the before snapshot is the version this save replaces.
	before, err := queries.LockProfile(ctx, repo.LockProfileParams{OrganizationID: organizationID, ID: profileID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, oops.C(oops.CodeNotFound)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, err, "lock device profile").LogError(ctx, s.logger)
	}
	if err := s.requireVersion(ctx, payload.ExpectedVersion, profileVersion(before), "profile"); err != nil {
		return nil, err
	}
	beforeConfigurations, err := loadConfigurations(ctx, dbtx, organizationID, []uuid.UUID{profileID})
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "list device profile configurations").LogError(ctx, s.logger)
	}

	row, err := queries.UpdateProfile(ctx, repo.UpdateProfileParams{
		OrganizationID: organizationID,
		ID:             profileID,
		Name:           input.name,
		Layer:          string(input.layer),
		Harnesses:      input.harnesses,
	})
	if err != nil {
		return nil, s.profileWriteError(ctx, err, input.name)
	}
	if err := queries.DeleteProfileConfigurations(ctx, repo.DeleteProfileConfigurationsParams{OrganizationID: organizationID, ProfileID: profileID}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "replace device profile configurations").LogError(ctx, s.logger)
	}
	if err := createConfigurations(ctx, queries, organizationID, profileID, input.configurations); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "create device profile configurations").LogError(ctx, s.logger)
	}

	if err := s.audit.LogDeviceProfileUpdate(ctx, dbtx, audit.LogDeviceProfileUpdateEvent{
		OrganizationID:              organizationID,
		Actor:                       actorOf(authCtx),
		ActorDisplayName:            authCtx.Email,
		ActorSlug:                   nil,
		DeviceProfileURN:            urn.NewDeviceProfile(profileID),
		ProfileName:                 row.Name,
		DeviceProfileSnapshotBefore: storedSnapshot(before, beforeConfigurations[profileID]),
		DeviceProfileSnapshotAfter:  input.snapshot(),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log device profile update").LogError(ctx, s.logger)
	}

	view, err := s.describeProfile(ctx, dbtx, organizationID, profileID)
	if err != nil {
		return nil, err
	}
	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit device profile update").LogError(ctx, s.logger)
	}
	return view, nil
}

// DeleteProfile implements gen.Service.
func (s *Service) DeleteProfile(ctx context.Context, payload *gen.DeleteProfilePayload) error {
	authCtx, err := s.requireOrgAdminMutation(ctx)
	if err != nil {
		return err
	}
	organizationID := authCtx.ActiveOrganizationID

	profileID, err := parseProfileID(payload.ID)
	if err != nil {
		return err
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "begin device profile delete").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	// Holding the rule list lock keeps a concurrent rule save from pointing
	// a new rule at this profile between the count and the delete.
	if err := queries.LockOrganizationRules(ctx, organizationID); err != nil {
		return oops.E(oops.CodeUnexpected, err, "lock device profile rules").LogError(ctx, s.logger)
	}

	// Then the profile row, as a save does, before reading or changing its
	// configurations.
	before, err := queries.LockProfile(ctx, repo.LockProfileParams{OrganizationID: organizationID, ID: profileID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.C(oops.CodeNotFound)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "lock device profile").LogError(ctx, s.logger)
	}
	if err := s.requireVersion(ctx, payload.ExpectedVersion, profileVersion(before), "profile"); err != nil {
		return err
	}
	ruleCount, err := queries.CountRulesForProfile(ctx, repo.CountRulesForProfileParams{OrganizationID: organizationID, ProfileID: profileID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count device profile rules").LogError(ctx, s.logger)
	}
	if ruleCount > 0 {
		return oops.E(oops.CodeConflict, nil, "profile %q is used by %d rules; remove it from the rule list first", before.Name, ruleCount).LogInfo(ctx, s.logger)
	}
	beforeConfigurations, err := loadConfigurations(ctx, dbtx, organizationID, []uuid.UUID{profileID})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "list device profile configurations").LogError(ctx, s.logger)
	}

	if err := queries.DeleteProfileConfigurations(ctx, repo.DeleteProfileConfigurationsParams{OrganizationID: organizationID, ProfileID: profileID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete device profile configurations").LogError(ctx, s.logger)
	}
	if _, err := queries.DeleteProfile(ctx, repo.DeleteProfileParams{OrganizationID: organizationID, ID: profileID}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "delete device profile").LogError(ctx, s.logger)
	}

	if err := s.audit.LogDeviceProfileDelete(ctx, dbtx, audit.LogDeviceProfileDeleteEvent{
		OrganizationID:              organizationID,
		Actor:                       actorOf(authCtx),
		ActorDisplayName:            authCtx.Email,
		ActorSlug:                   nil,
		DeviceProfileURN:            urn.NewDeviceProfile(profileID),
		ProfileName:                 before.Name,
		DeviceProfileSnapshotBefore: storedSnapshot(before, beforeConfigurations[profileID]),
	}); err != nil {
		return oops.E(oops.CodeUnexpected, err, "log device profile delete").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return oops.E(oops.CodeUnexpected, err, "commit device profile delete").LogError(ctx, s.logger)
	}
	return nil
}

// ListRules implements gen.Service.
func (s *Service) ListRules(ctx context.Context, _ *gen.ListRulesPayload) (*gen.DeviceProfileRulesResult, error) {
	authCtx, err := s.requireOrgRead(ctx)
	if err != nil {
		return nil, err
	}

	// The rules and their version come from one snapshot, so the version
	// describes exactly the list returned.
	dbtx, err := s.beginSnapshot(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin device profile rules read").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })

	rules, err := LoadRules(ctx, dbtx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load device profile rules").LogError(ctx, s.logger)
	}
	version, err := repo.New(dbtx).GetRuleListVersion(ctx, authCtx.ActiveOrganizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get device profile rules version").LogError(ctx, s.logger)
	}
	return s.rulesResult(ctx, rules, rulesVersion(version))
}

// ReplaceRules implements gen.Service.
func (s *Service) ReplaceRules(ctx context.Context, payload *gen.ReplaceRulesPayload) (*gen.DeviceProfileRulesResult, error) {
	authCtx, err := s.requireOrgAdminMutation(ctx)
	if err != nil {
		return nil, err
	}
	organizationID := authCtx.ActiveOrganizationID

	if len(payload.Rules) > maxRules {
		return nil, oops.E(oops.CodeBadRequest, nil, "a rule list holds at most %d rules", maxRules).LogInfo(ctx, s.logger)
	}

	dbtx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "begin device profile rules replace").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return dbtx.Rollback(ctx) })
	queries := repo.New(dbtx)

	if err := queries.LockOrganizationRules(ctx, organizationID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "lock device profile rules").LogError(ctx, s.logger)
	}
	beforeVersion, err := queries.GetRuleListVersion(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get device profile rules version").LogError(ctx, s.logger)
	}
	if err := s.requireVersion(ctx, payload.ExpectedVersion, rulesVersion(beforeVersion), "rule list"); err != nil {
		return nil, err
	}
	before, err := LoadRules(ctx, dbtx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load device profile rules").LogError(ctx, s.logger)
	}
	// Audiences already in the list are kept as stored, even when they no
	// longer resolve (a deleted directory group), so a list holding stale
	// rules can still be reordered and pruned. Only new audiences are
	// validated.
	storedAudiences := make(map[string]bool, len(before))
	for _, rule := range before {
		storedAudiences[rule.PrincipalURN] = true
	}

	type ruleInput struct {
		principalURN string
		profileID    uuid.UUID
	}
	inputs := make([]ruleInput, 0, len(payload.Rules))
	for i, rule := range payload.Rules {
		if rule == nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "rule %d: an entry is empty", i+1).LogInfo(ctx, s.logger)
		}
		principalURN := strings.TrimSpace(rule.PrincipalUrn)
		if !storedAudiences[principalURN] {
			principalURN, err = assignments.NormalizeAudience(ctx, dbtx, organizationID, principalURN)
			switch {
			case errors.Is(err, assignments.ErrInvalid):
				return nil, oops.E(oops.CodeBadRequest, err, "rule %d: %q is not an audience in this organization", i+1, rule.PrincipalUrn).LogInfo(ctx, s.logger)
			case err != nil:
				return nil, oops.E(oops.CodeUnexpected, err, "validate device profile rule audience").LogError(ctx, s.logger)
			}
		}

		profileID, err := uuid.Parse(rule.ProfileID)
		if err != nil {
			return nil, oops.E(oops.CodeBadRequest, err, "rule %d: invalid profile id", i+1).LogInfo(ctx, s.logger)
		}
		_, err = queries.GetProfile(ctx, repo.GetProfileParams{OrganizationID: organizationID, ID: profileID})
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return nil, oops.E(oops.CodeBadRequest, err, "rule %d: profile not found", i+1).LogInfo(ctx, s.logger)
		case err != nil:
			return nil, oops.E(oops.CodeUnexpected, err, "get device profile for rule").LogError(ctx, s.logger)
		}

		inputs = append(inputs, ruleInput{principalURN: principalURN, profileID: profileID})
	}

	if err := queries.DeleteRules(ctx, organizationID); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "clear device profile rules").LogError(ctx, s.logger)
	}
	for i, input := range inputs {
		if _, err := queries.CreateRule(ctx, repo.CreateRuleParams{
			OrganizationID: organizationID,
			Position:       int32(i),
			PrincipalUrn:   input.principalURN,
			ProfileID:      input.profileID,
		}); err != nil {
			return nil, oops.E(oops.CodeUnexpected, err, "create device profile rule").LogError(ctx, s.logger)
		}
	}

	after, err := LoadRules(ctx, dbtx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load device profile rules").LogError(ctx, s.logger)
	}
	afterVersion, err := queries.GetRuleListVersion(ctx, organizationID)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "get device profile rules version").LogError(ctx, s.logger)
	}
	result, err := s.rulesResult(ctx, after, rulesVersion(afterVersion))
	if err != nil {
		return nil, err
	}

	if err := s.audit.LogDeviceProfileRulesReplace(ctx, dbtx, audit.LogDeviceProfileRulesReplaceEvent{
		OrganizationID:                   organizationID,
		Actor:                            actorOf(authCtx),
		ActorDisplayName:                 authCtx.Email,
		ActorSlug:                        nil,
		DeviceProfileRulesSnapshotBefore: rulesSnapshot(before),
		DeviceProfileRulesSnapshotAfter:  rulesSnapshot(after),
	}); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "log device profile rules replace").LogError(ctx, s.logger)
	}

	if err := dbtx.Commit(ctx); err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "commit device profile rules replace").LogError(ctx, s.logger)
	}
	return result, nil
}

// requireVersion refuses a write whose expected version, when given, is not
// the current one. Callers hold the lock that serializes writes to what the
// version describes.
func (s *Service) requireVersion(ctx context.Context, expected *string, current string, what string) error {
	if expected == nil || *expected == current {
		return nil
	}
	return oops.E(oops.CodeConflict, nil, "the %s changed since it was read; read it again and retry", what).LogInfo(ctx, s.logger)
}

func (s *Service) rulesResult(ctx context.Context, rules []Rule, version string) (*gen.DeviceProfileRulesResult, error) {
	warnings, err := CheckRules(rules)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "check device profile rules").LogError(ctx, s.logger)
	}

	result := &gen.DeviceProfileRulesResult{
		Rules:    make([]*gen.DeviceProfileRule, 0, len(rules)),
		Warnings: make([]*gen.DeviceProfileRuleWarning, 0, len(warnings)),
		Version:  version,
	}
	for _, rule := range rules {
		result.Rules = append(result.Rules, &gen.DeviceProfileRule{
			ID:           rule.ID.String(),
			Position:     int(rule.Position),
			PrincipalUrn: rule.PrincipalURN,
			ProfileID:    rule.Profile.ID.String(),
			ProfileName:  rule.Profile.Name,
		})
	}
	for _, warning := range warnings {
		result.Warnings = append(result.Warnings, &gen.DeviceProfileRuleWarning{
			Kind:     string(warning.Kind),
			RuleID:   warning.Rule.RuleID.String(),
			Position: int(warning.Rule.Position),
			Message:  warning.Message,
		})
	}
	return result, nil
}

// CheckPerson implements gen.Service.
func (s *Service) CheckPerson(ctx context.Context, payload *gen.CheckPersonPayload) (*gen.CheckDeviceProfilePersonResult, error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil {
		return nil, oops.C(oops.CodeUnauthorized)
	}
	// Shows another person's audiences and settings, so it needs admin.
	// Legacy API keys skip grant checks, so they are refused outright.
	if err := s.authz.Require(ctx, authz.Org(authz.OrgIDFrom(authCtx.ActiveOrganizationID)).Admin()); err != nil {
		return nil, err
	}
	if authz.IsLegacyAPIKey(ctx) {
		return nil, oops.E(oops.CodeForbidden, nil, "checking a person's device settings needs a signed-in admin or a principal API key").LogWarn(ctx, s.logger)
	}
	organizationID := authCtx.ActiveOrganizationID
	email := conv.NormalizeEmail(payload.Email)
	result := &gen.CheckDeviceProfilePersonResult{Email: email, Resolutions: []*gen.DeviceProfileResolution{}}

	// The preview shows the organization's policy for the address. It does
	// not consult the platform-wide block list, which is staff state that
	// tenant admins do not see; delivery still applies it.
	principals, err := plugins.ResolveAudiencePrincipals(ctx, s.db, organizationID, email)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve person principals").LogError(ctx, s.logger)
	}

	rules, err := LoadMatchingRules(ctx, s.db, organizationID, principals)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "load matching device profile rules").LogError(ctx, s.logger)
	}
	resolutions, err := Resolve(rules)
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "resolve device profiles").LogError(ctx, s.logger)
	}
	for _, resolution := range resolutions {
		result.Resolutions = append(result.Resolutions, resolutionView(resolution))
	}
	return result, nil
}

func parseProfileID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeBadRequest, err, "invalid profile id")
	}
	return id, nil
}

func (s *Service) profileWriteError(ctx context.Context, err error, name string) error {
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation:
		return oops.E(oops.CodeConflict, err, "a profile named %q already exists", name).LogInfo(ctx, s.logger)
	case errors.Is(err, pgx.ErrNoRows):
		return oops.C(oops.CodeNotFound)
	default:
		return oops.E(oops.CodeUnexpected, err, "save device profile").LogError(ctx, s.logger)
	}
}

func createConfigurations(ctx context.Context, queries *repo.Queries, organizationID string, profileID uuid.UUID, configurations []validatedConfiguration) error {
	for _, config := range configurations {
		if _, err := queries.CreateProfileConfiguration(ctx, repo.CreateProfileConfigurationParams{
			OrganizationID: organizationID,
			ProfileID:      profileID,
			Type:           string(config.typ),
			Body:           config.body,
		}); err != nil {
			return fmt.Errorf("create %s configuration: %w", config.typ, err)
		}
	}
	return nil
}

// loadConfigurations returns the stored configurations of the given profiles,
// grouped by profile. They are parsed in buildProfile, where the profile's
// layer is known.
func loadConfigurations(ctx context.Context, db repo.DBTX, organizationID string, profileIDs []uuid.UUID) (map[uuid.UUID][]repo.DeviceAgentProfileConfiguration, error) {
	out := map[uuid.UUID][]repo.DeviceAgentProfileConfiguration{}
	if len(profileIDs) == 0 {
		return out, nil
	}

	rows, err := repo.New(db).ListProfileConfigurations(ctx, repo.ListProfileConfigurationsParams{
		OrganizationID: organizationID,
		ProfileIds:     profileIDs,
	})
	if err != nil {
		return nil, fmt.Errorf("list device profile configurations: %w", err)
	}
	for _, row := range rows {
		out[row.ProfileID] = append(out[row.ProfileID], row)
	}
	return out, nil
}
