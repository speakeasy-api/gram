package agentmanagement

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	"goa.design/goa/v3/security"

	gen "github.com/speakeasy-api/gram/server/gen/agents"
	srv "github.com/speakeasy-api/gram/server/gen/http/agents/server"
	"github.com/speakeasy-api/gram/server/internal/agentownership"
	"github.com/speakeasy-api/gram/server/internal/agents"
	"github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/auth"
	"github.com/speakeasy-api/gram/server/internal/auth/sessions"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orghost"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/workloadadmission"
)

// Platform MCP: intentionally omitted for now, one outcome at a time.
//
// The outcomes this service adds are agent-identity administration for an org
// admin: register an agent, rename it, suspend and resume it, revoke it,
// delete it, issue it a credential, and read an agent with its accountable
// owner. No existing Platform MCP tool represents any of them — the closest,
// list_access_members and search_users, answer "which people hold MCP access"
// and return masked identities only, and the access-role mutations pass
// AgentIds: nil on purpose, so they never touch agent principals.
//
//   - Credential issuance is omitted permanently, not deferred. The only
//     useful result is a plaintext secret, which the Platform MCP contract never
//     returns, and an agent-driven issuance would lose the dashboard's
//     show-once handoff. The runtime-gateway lookup supports that same
//     credential handoff and is not an independent user outcome, so it does not
//     add a Platform MCP tool. This is the same reasoning as the plugin
//     observability rotation omission (internal/plugins/rotate_observability.go).
//
//   - The server-address lookup (listServerAddresses) adds no tool either. It
//     answers where an agent's workload should point its MCP client, which is
//     the last step of the same credential handoff, and its answer is only
//     useful next to the key the dashboard shows once. get_agent_mcp_access
//     already answers which servers an agent may call, and nothing in it is
//     stale: it returns no addresses.
//
//   - Register, rename, suspend, resume, revoke and delete are deferred while
//     the capability sits behind the agent-management rollout and its product
//     contract is still moving: lifecycle vocabulary, the delegable-grant
//     ceiling, and ownership transfer all change shape in this change set, and
//     the skill's rule is not to expose a capability whose authorization and
//     product contract are not ready. Registering an agent is also not a
//     standalone outcome without the credential step above, so it would hand an
//     agent a half-provisioned identity it cannot finish. Suspend and revoke are
//     the strongest first candidates once the contract settles: bounded, exactly
//     targeted, already audited, and the operationally urgent ones.
//
//   - The agent-with-owner read is the most plausible candidate and is deferred
//     on a privacy decision rather than on readiness. Nothing in Platform MCP
//     returns an unmasked organization member today, so naming an owner would
//     set a new precedent; the contract-consistent shape is a masked identity
//     plus the opaque user reference search_users already mints, which an admin
//     can then pivot through get_user_metrics_summary under its own audit entry.
//     Note that agent:read is admin-only and does not expand from org:admin, so
//     the tool's discovery and live authorization cannot reuse an existing
//     member-default scope.
//
//   - Connection blocks (an owner blocking an agent on their own
//     connection) and auth client restrictions in agent policy are deferred.
//     They take effect only once auth client permissions are enforced, and no
//     dashboard surface uses them yet; add the tool beside that UI so both
//     share one product contract. The existing Platform MCP access tools never
//     touch agent principals, so they need no change.
//
//   - Agent role assignment is deferred with the rest, for the same reason and
//     not by oversight. The access API and the role dialog now take agent_ids,
//     while Platform MCP's CreateRoleTx and UpdateRoleTx still pass
//     AgentIds: nil, so an MCP caller editing a role cannot silently drop the
//     agents already on it — the nil is "leave alone", not "clear". Exposing
//     assignment before the lifecycle contract settles would let an agent grant
//     another agent standing access, which is the one mutation here that widens
//     authority rather than narrowing it.
//
// Revisit when the rollout flag is retired. Evidence that the deferred lane is
// ready: agent:read grants are stable, the lifecycle enum is closed, and the
// owner identity has an agreed masked wire form.
type sessionAuthorizer interface {
	Authorize(context.Context, string, *security.APIKeyScheme) (context.Context, error)
}

type Service struct {
	tracer              trace.Tracer
	logger              *slog.Logger
	db                  *pgxpool.Pool
	auth                sessionAuthorizer
	authorizer          *Authorizer
	authz               *authz.Engine
	audit               *audit.Logger
	sessionTokens       sessionTokenRevoker
	sessionRevoker      agentSessionRevoker
	runtimeGatewayHosts *orghost.Resolver
	serverAddresses     ServerAddressResolver
}

var _ gen.Service = (*Service)(nil)
var _ gen.Auther = (*Service)(nil)

func NewService(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	db *pgxpool.Pool,
	sessionManager *sessions.Manager,
	authzEngine *authz.Engine,
	auditLogger *audit.Logger,
	sessionTokens sessionTokenRevoker,
	sessionRevoker agentSessionRevoker,
) *Service {
	logger = logger.With(attr.SlogComponent("agents"))
	return &Service{
		tracer:              tracerProvider.Tracer("github.com/speakeasy-api/gram/server/internal/agents"),
		logger:              logger,
		db:                  db,
		auth:                auth.New(logger, db, sessionManager, authzEngine),
		authorizer:          NewAuthorizer(authzEngine),
		authz:               authzEngine,
		audit:               auditLogger,
		sessionTokens:       sessionTokens,
		sessionRevoker:      sessionRevoker,
		runtimeGatewayHosts: nil,
		serverAddresses:     nil,
	}
}

func Attach(mux goahttp.Muxer, service *Service) {
	endpoints := gen.NewEndpoints(service)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(service.tracer))
	srv.Mount(mux, srv.New(endpoints, mux, requestDecoder, goahttp.ResponseEncoder, nil, nil))
}

func (s *Service) APIKeyAuth(ctx context.Context, key string, schema *security.APIKeyScheme) (context.Context, error) {
	authorizedCtx, err := s.auth.Authorize(ctx, key, schema)
	if err != nil {
		return authorizedCtx, fmt.Errorf("authorize agent management session: %w", err)
	}
	return authorizedCtx, nil
}

func (s *Service) Create(ctx context.Context, payload *gen.CreatePayload) (*gen.ManagedAgent, error) {
	name, err := validateName(payload.Name)
	if err != nil {
		return nil, err
	}
	agentID, err := uuid.NewV7()
	if err != nil {
		return nil, oops.E(oops.CodeUnexpected, err, "generate agent id").LogError(ctx, s.logger)
	}

	var result *gen.ManagedAgent
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		authCtx, ok := contextAuth(ctx)
		if !ok {
			return oops.C(oops.CodeUnauthorized)
		}
		ownerUserID := authCtx.UserID
		if payload.OwnerUserID != nil && *payload.OwnerUserID != "" {
			ownerUserID = *payload.OwnerUserID
		}

		human, err := s.authorizer.RequireCreate(ctx, tx, agentID, ownerUserID)
		if err != nil {
			return err
		}
		// Project binding is an explicit choice, as it is for API keys: the
		// caller asks for an organization-wide agent by omitting it, rather
		// than having whatever project the dashboard happened to be in
		// silently attached. It narrows nothing by itself — policy grants
		// remain the only thing that decides what an agent can reach.
		projectID, err := parseAgentProjectID(payload.ProjectID)
		if err != nil {
			return err
		}
		// The composite key proves tenancy but not liveness — projects are soft
		// deleted, so the foreign key still matches one that is gone. Check it
		// under a row lock so creation serializes with concurrent soft deletion.
		if projectID.Valid {
			if _, err := projectsrepo.New(tx).GetProjectByIDAndOrganizationIDForUpdate(ctx, projectsrepo.GetProjectByIDAndOrganizationIDForUpdateParams{
				ID:             projectID.UUID,
				OrganizationID: human.Auth.ActiveOrganizationID,
			}); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return oops.E(oops.CodeNotFound, err, "project not found")
				}
				return oops.E(oops.CodeUnexpected, err, "read agent project").LogError(ctx, s.logger)
			}
		}
		agent, err := repo.New(tx).CreateAgentWithID(ctx, repo.CreateAgentWithIDParams{
			ID:             agentID,
			OrganizationID: human.Auth.ActiveOrganizationID,
			OwnerUserID:    ownerUserID,
			ProjectID:      projectID,
			Name:           name,
		})
		if err != nil {
			return mapWriteError(err, "agent name is already in use")
		}
		if err := s.logAgent(ctx, tx, human, audit.ActionAgentCreate, nil, &agent); err != nil {
			return err
		}
		// Initial policy is bounded by caller and owner authority. Credential
		// issuance independently checks its requested delegation against live policy.
		for _, grant := range payload.PolicyGrants {
			if grant == nil {
				return oops.E(oops.CodeBadRequest, nil, "agent policy grant is required")
			}
			scope, selectorRaw, err := validatePolicyGrant(grant.Scope, grant.Effect, grant.Selector)
			if err != nil {
				return err
			}
			if _, err := s.createPolicyGrant(ctx, tx, human, agent, scope, selectorRaw); err != nil {
				return err
			}
		}
		result, err = s.view(ctx, tx, human, agent)
		return err
	})
	if err != nil {
		return nil, s.serviceError(ctx, err, "create agent")
	}
	return result, nil
}

func (s *Service) Get(ctx context.Context, payload *gen.GetPayload) (*gen.ManagedAgent, error) {
	agentID, err := parseAgentID(payload.ID)
	if err != nil {
		return nil, err
	}
	human, agent, err := s.authorizer.RequireAgent(ctx, s.db, agentID, OwnedAgentRead)
	if err != nil {
		return nil, s.serviceError(ctx, err, "read agent")
	}
	result, err := s.view(ctx, s.db, human, agent)
	if err != nil {
		return nil, s.serviceError(ctx, err, "build agent response")
	}
	return result, nil
}

func (s *Service) Rename(ctx context.Context, payload *gen.RenamePayload) (*gen.ManagedAgent, error) {
	name, err := validateName(payload.Name)
	if err != nil {
		return nil, err
	}
	return s.mutate(ctx, payload.ID, audit.ActionAgentRename, func(ctx context.Context, tx pgx.Tx, human HumanContext, before repo.Agent) (repo.Agent, error) {
		return repo.New(tx).RenameAgent(ctx, repo.RenameAgentParams{Name: name, OrganizationID: human.Auth.ActiveOrganizationID, ID: before.ID})
	})
}

func (s *Service) Transfer(ctx context.Context, payload *gen.TransferPayload) (*gen.ManagedAgent, error) {
	return s.changeOwner(ctx, payload.AgentID, payload.OwnerUserID, false)
}

func (s *Service) Reassign(ctx context.Context, payload *gen.ReassignPayload) (*gen.ManagedAgent, error) {
	return s.changeOwner(ctx, payload.AgentID, payload.OwnerUserID, true)
}

func (s *Service) changeOwner(ctx context.Context, rawID, ownerUserID string, explicitReassignment bool) (*gen.ManagedAgent, error) {
	agentID, err := parseAgentID(rawID)
	if err != nil {
		return nil, err
	}
	ownerUserID = strings.TrimSpace(ownerUserID)
	if ownerUserID == "" {
		return nil, oops.E(oops.CodeBadRequest, nil, "replacement owner is required")
	}

	action := audit.ActionAgentTransfer
	operation := "transfer agent"
	if explicitReassignment {
		action = audit.ActionAgentReassign
		operation = "reassign agent"
	}

	var result *gen.ManagedAgent
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		human, before, err := s.authorizer.RequireTransfer(ctx, tx, agentID, ownerUserID)
		if err != nil {
			return err
		}

		var after repo.Agent
		if explicitReassignment {
			after, err = repo.New(tx).ReassignAgent(ctx, repo.ReassignAgentParams{
				OwnerUserID: ownerUserID, OrganizationID: human.Auth.ActiveOrganizationID, ID: before.ID,
			})
		} else {
			after, err = repo.New(tx).TransferAgent(ctx, repo.TransferAgentParams{
				OwnerUserID: ownerUserID, OrganizationID: human.Auth.ActiveOrganizationID, ID: before.ID,
			})
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeConflict, nil, "agent ownership transition is not allowed")
		}
		if err != nil {
			return fmt.Errorf("change agent owner: %w", err)
		}
		if err := s.logAgent(ctx, tx, human, action, &before, &after); err != nil {
			return err
		}
		result, err = s.view(ctx, tx, human, after)
		return err
	})
	if err != nil {
		return nil, s.serviceError(ctx, err, operation)
	}
	return result, nil
}

func (s *Service) Suspend(ctx context.Context, payload *gen.SuspendPayload) (*gen.ManagedAgent, error) {
	return s.mutate(ctx, payload.AgentID, audit.ActionAgentSuspend, func(ctx context.Context, tx pgx.Tx, human HumanContext, before repo.Agent) (repo.Agent, error) {
		return repo.New(tx).SuspendAgent(ctx, repo.SuspendAgentParams{OrganizationID: human.Auth.ActiveOrganizationID, ID: before.ID})
	})
}

func (s *Service) Resume(ctx context.Context, payload *gen.ResumePayload) (*gen.ManagedAgent, error) {
	return s.mutate(ctx, payload.AgentID, audit.ActionAgentResume, func(ctx context.Context, tx pgx.Tx, human HumanContext, before repo.Agent) (repo.Agent, error) {
		return repo.New(tx).ResumeAgent(ctx, repo.ResumeAgentParams{OrganizationID: human.Auth.ActiveOrganizationID, ID: before.ID})
	})
}

func (s *Service) Revoke(ctx context.Context, payload *gen.RevokePayload) (*gen.ManagedAgent, error) {
	return s.mutate(ctx, payload.AgentID, audit.ActionAgentRevoke, func(ctx context.Context, tx pgx.Tx, human HumanContext, before repo.Agent) (repo.Agent, error) {
		return repo.New(tx).RevokeAgent(ctx, repo.RevokeAgentParams{OrganizationID: human.Auth.ActiveOrganizationID, ID: before.ID})
	})
}

func (s *Service) Delete(ctx context.Context, payload *gen.DeletePayload) error {
	_, err := s.mutate(ctx, payload.AgentID, audit.ActionAgentDelete, func(ctx context.Context, tx pgx.Tx, human HumanContext, before repo.Agent) (repo.Agent, error) {
		// A deleted agent's workload rules are withdrawn with it. Left live they
		// would keep their subjects from being admitted to another agent, with
		// no agent page left to withdraw them from. Revoking an agent keeps its
		// rules, because a revoked agent still has that page.
		if err := workloadadmission.WithdrawForAgent(ctx, tx, s.audit, workloadadmission.Actor{
			Principal:   urn.NewPrincipal(urn.PrincipalTypeUser, human.Auth.UserID),
			DisplayName: human.Auth.Email,
		}, human.Auth.ActiveOrganizationID, before.ID); err != nil {
			return before, fmt.Errorf("withdraw agent workload rules: %w", err)
		}

		q := repo.New(tx)

		after, err := q.DeleteAgent(ctx, repo.DeleteAgentParams{OrganizationID: human.Auth.ActiveOrganizationID, ID: before.ID})
		if err != nil {
			return after, fmt.Errorf("delete agent: %w", err)
		}

		if err := q.DeleteAgentPrincipalGrants(ctx, repo.DeleteAgentPrincipalGrantsParams{OrganizationID: human.Auth.ActiveOrganizationID, AgentID: before.ID}); err != nil {
			return after, fmt.Errorf("delete agent grants: %w", err)
		}

		return after, nil
	})
	return err
}

type agentMutation func(context.Context, pgx.Tx, HumanContext, repo.Agent) (repo.Agent, error)

func (s *Service) mutate(ctx context.Context, rawID string, action audit.Action, mutation agentMutation) (*gen.ManagedAgent, error) {
	agentID, err := parseAgentID(rawID)
	if err != nil {
		return nil, err
	}

	var result *gen.ManagedAgent
	err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		human, before, err := s.authorizer.RequireAgentForUpdate(ctx, tx, agentID, OwnedAgentSetup)
		if err != nil {
			return err
		}
		after, err := mutation(ctx, tx, human, before)
		if errors.Is(err, pgx.ErrNoRows) {
			return oops.E(oops.CodeConflict, nil, "agent lifecycle transition is not allowed")
		}
		if err != nil {
			return mapWriteError(err, "agent name is already in use")
		}
		if err := s.logAgent(ctx, tx, human, action, &before, &after); err != nil {
			return err
		}
		result, err = s.view(ctx, tx, human, after)
		return err
	})
	if err != nil {
		return nil, s.serviceError(ctx, err, string(action))
	}
	return result, nil
}

func (s *Service) logAgent(ctx context.Context, tx pgx.Tx, human HumanContext, action audit.Action, before, after *repo.Agent) error {
	var beforeSnapshot *audit.AgentSnapshot
	if before != nil {
		beforeSnapshot = agentAuditSnapshot(*before)
	}
	afterSnapshot := agentAuditSnapshot(*after)
	if err := s.audit.LogAgent(ctx, tx, audit.LogAgentEvent{
		OrganizationID:   human.Auth.ActiveOrganizationID,
		AgentURN:         urn.NewAgentIdentity(after.ID.String()),
		Actor:            urn.NewPrincipal(urn.PrincipalTypeUser, human.Auth.UserID),
		ActorDisplayName: human.Auth.Email,
		Action:           action,
		Name:             after.Name,
		Before:           beforeSnapshot,
		After:            afterSnapshot,
	}); err != nil {
		return fmt.Errorf("log %s audit event: %w", action, err)
	}
	return nil
}

func (s *Service) view(ctx context.Context, db repo.DBTX, human HumanContext, agent repo.Agent) (*gen.ManagedAgent, error) {
	permissions, err := s.authorizer.Permissions(ctx, human, agent)
	if err != nil {
		return nil, fmt.Errorf("evaluate agent permissions: %w", err)
	}
	ownerProfile, err := s.ownerProfile(ctx, db, agent.OrganizationID, agent.OwnerUserID)
	if err != nil {
		return nil, err
	}
	view := managedAgentView(agent, permissions, ownerProfile)
	if err := s.addConnectionHealth(ctx, db, agent.OrganizationID, []*gen.ManagedAgent{view}); err != nil {
		return nil, err
	}
	return view, nil
}

func (s *Service) ownerProfile(ctx context.Context, db repo.DBTX, organizationID, ownerUserID string) (*gen.AgentOwnerProfile, error) {
	profile, err := repo.New(db).GetAgentOwnerProfile(ctx, repo.GetAgentOwnerProfileParams{OrganizationID: organizationID, OwnerUserID: ownerUserID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("load agent owner profile: %w", err)
	}
	var ownerProfile *gen.AgentOwnerProfile
	if err == nil {
		ownerProfile = &gen.AgentOwnerProfile{DisplayName: profile.DisplayName, PhotoURL: nil}
		if profile.PhotoUrl.Valid {
			ownerProfile.PhotoURL = &profile.PhotoUrl.String
		}
	}
	return ownerProfile, nil
}

func managedAgentView(agent repo.Agent, permissions AgentPermissions, ownerProfile *gen.AgentOwnerProfile) *gen.ManagedAgent {
	result := &gen.ManagedAgent{
		OwnerProfile:                ownerProfile,
		ConnectionNeedsRefresh:      nil,
		ID:                          agent.ID.String(),
		OwnerUserID:                 agent.OwnerUserID,
		OwnerReassignmentRequiredAt: nil,
		OwnerReassignmentReason:     nil,
		Name:                        agent.Name,
		ProjectID:                   nil,
		Lifecycle:                   gen.AgentLifecycle(agents.DeriveLifecycle(agent)),
		Permissions: &gen.AgentPermissions{
			Read:      permissions.Read,
			Write:     permissions.Write,
			Authorize: permissions.Authorize,
			Transfer:  permissions.Transfer,
		},
		CreatedAt: agent.CreatedAt.Time.Format(time.RFC3339Nano),
		UpdatedAt: agent.UpdatedAt.Time.Format(time.RFC3339Nano),
	}
	if agent.ProjectID.Valid {
		value := agent.ProjectID.UUID.String()
		result.ProjectID = &value
	}
	if agent.OwnerReassignmentRequiredAt.Valid {
		value := agent.OwnerReassignmentRequiredAt.Time.Format(time.RFC3339Nano)
		result.OwnerReassignmentRequiredAt = &value
	}
	if agent.OwnerReassignmentReason.Valid {
		value := agent.OwnerReassignmentReason.String
		result.OwnerReassignmentReason = &value
	}
	return result
}

func agentAuditSnapshot(agent repo.Agent) *audit.AgentSnapshot {
	return agentownership.AgentAuditSnapshot(agent)
}

// parseAgentProjectID turns the optional project binding on a create payload
// into a nullable column value. An empty string is treated as omitted so a
// cleared form field means organization-wide rather than a parse error.
func parseAgentProjectID(raw *string) (uuid.NullUUID, error) {
	if raw == nil || strings.TrimSpace(*raw) == "" {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, nil
	}
	projectID, err := uuid.Parse(strings.TrimSpace(*raw))
	if err != nil || projectID == uuid.Nil {
		return uuid.NullUUID{UUID: uuid.Nil, Valid: false}, oops.E(oops.CodeBadRequest, err, "invalid project id")
	}
	return uuid.NullUUID{UUID: projectID, Valid: true}, nil
}

func parseAgentID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, oops.E(oops.CodeBadRequest, err, "invalid agent id")
	}
	return id, nil
}

func validateName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", oops.E(oops.CodeBadRequest, nil, "agent name is required")
	}
	if len([]rune(name)) > 120 {
		return "", oops.E(oops.CodeBadRequest, nil, "agent name must be at most 120 characters")
	}
	return name, nil
}

func mapWriteError(err error, conflictMessage string) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == pgerrcode.UniqueViolation {
		return oops.E(oops.CodeConflict, err, "%s", conflictMessage)
	}
	// A project binding the caller's organization does not own trips the
	// composite key. That is the client naming a project that does not exist
	// for them, not a fault, so it must not surface as an internal error.
	if errors.As(err, &pgErr) &&
		pgErr.Code == pgerrcode.ForeignKeyViolation &&
		pgErr.ConstraintName == "agents_organization_id_project_id_fkey" {
		return oops.E(oops.CodeNotFound, err, "project not found")
	}
	return err
}

func (s *Service) serviceError(ctx context.Context, err error, operation string) error {
	if _, ok := errors.AsType[*oops.ShareableError](err); ok {
		return err
	}
	return oops.E(oops.CodeUnexpected, err, "%s", operation).LogError(ctx, s.logger)
}

func contextAuth(ctx context.Context) (*contextvalues.AuthContext, bool) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	return authCtx, ok && authCtx != nil
}

// addConnectionHealth batches only already-authorized agents, including the single-agent view.
func (s *Service) addConnectionHealth(ctx context.Context, db repo.DBTX, organizationID string, items []*gen.ManagedAgent) error {
	ids := make([]uuid.UUID, 0, len(items))
	for _, item := range items {
		ids = append(ids, uuid.MustParse(item.ID))
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := repo.New(db).ListAgentsNeedingConnectionRefresh(ctx, repo.ListAgentsNeedingConnectionRefreshParams{OrganizationID: organizationID, AgentIds: ids})
	if err != nil {
		return fmt.Errorf("load agent connection health: %w", err)
	}
	needsRefresh := make(map[string]bool, len(rows))
	for _, id := range rows {
		needsRefresh[id.String()] = true
	}
	for _, item := range items {
		value := needsRefresh[item.ID]
		item.ConnectionNeedsRefresh = &value
	}
	return nil
}
