package assistants

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/gram/server/internal/agents"
	agentrepo "github.com/speakeasy-api/gram/server/internal/agents/repo"
	"github.com/speakeasy-api/gram/server/internal/agents/runtimepolicy"
	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/securityevent"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/issuerurl"

	"github.com/speakeasy-api/gram/server/internal/urn"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	workloadrepo "github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

// KitWorkloadBinding records an exact, runtime-owned admission, not a credential.
type KitWorkloadBinding struct {
	MCPProjectGateway bool                              `json:"mcp_project_gateway,omitempty"`
	IssuerID          uuid.UUID                         `json:"issuer_id"`
	Subject           string                            `json:"subject"`
	Identity          assistantidentity.RuntimeIdentity `json:"identity"`
	ServiceAccount    string                            `json:"service_account"`
	Audience          string                            `json:"audience"`
	Generation        string                            `json:"generation"`
}

func kitWorkloadSubject(r assistantRuntimeRecord, c KitLocalCompositionConfig, gateway string) (string, string, error) {
	if r.ID == uuid.Nil || gateway == "" {
		return "", "", ErrKitRuntimeBinding
	}
	if c.ateIdentity != nil {
		if c.nativeIdentity != nil || c.ateIdentity.Atespace == "" || c.ateIdentity.ActorName == "" || !kitATENamePattern.MatchString(c.ateIdentity.Atespace) || !kitATENamePattern.MatchString(c.ateIdentity.ActorName) {
			return "", "", ErrKitRuntimeBinding
		}
		return "actor/" + c.ateIdentity.Atespace + "/" + c.ateIdentity.ActorName, "", nil
	}
	if c.Environment == "local" {
		if strings.TrimSpace(c.WorkloadSubject) == "" {
			return "", "", errors.New("kit workload subject is required")
		}
		return c.WorkloadSubject, "", nil
	}
	if c.WorkloadNamespace == "" || strings.ContainsAny(c.WorkloadNamespace, ":/ ") {
		return "", "", errors.New("kit workload namespace is required")
	}
	digest := sha256.Sum256([]byte(gateway))
	sa := fmt.Sprintf("kit-%s-%x", strings.ReplaceAll(r.ID.String(), "-", ""), digest[:8])
	if c.nativeIdentity == nil {
		return "", "", errors.New("kit GKE requires native Agent Identity configuration")
	}
	if err := c.nativeIdentity.Validate(); err != nil {
		return "", "", err
	}
	if c.WorkloadIssuerURL != c.nativeIdentity.issuer() || c.WorkloadJWKSURL != c.nativeIdentity.issuer()+"/openid/jwks" {
		return "", "", ErrKitRuntimeBinding
	}
	return c.nativeIdentity.subject(c.WorkloadNamespace, sa), sa, nil
}

func kitWorkloadIssuerName(issuer string) string {
	sum := sha256.Sum256([]byte(issuer))
	return fmt.Sprintf("kit-runtime-%x", sum[:16])
}

func kitWorkloadIdentityMatches(r assistantRuntimeRecord, identity assistantidentity.RuntimeIdentity) bool {
	return r.RuntimeVersion == 3 && r.ID != uuid.Nil && r.ProjectID != uuid.Nil && r.AssistantID != uuid.Nil && identity.ProjectID == r.ProjectID && identity.AssistantID == r.AssistantID && identity.OrganizationID != "" && identity.AgentID != uuid.Nil && identity.BindingID != uuid.Nil && identity.BindingGeneration > 0
}

// The caller owns the runtime lifecycle fence. Local callers get an atomic
// transaction here; GKE callers keep writes in their existing lifecycle transaction.
func (s *ServiceCore) provisionKitWorkload(ctx context.Context, r assistantRuntimeRecord, c KitLocalCompositionConfig, identity assistantidentity.RuntimeIdentity, gateway string) (*KitWorkloadBinding, error) {
	if !kitWorkloadIdentityMatches(r, identity) {
		return nil, ErrKitRuntimeBinding
	}
	subject, sa, err := kitWorkloadSubject(r, c, gateway)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	canonicalIssuer, err := issuerurl.ParseHTTPSOnly(c.WorkloadIssuerURL)
	if err != nil {
		return nil, fmt.Errorf("kit workload issuer must be an HTTPS URL: %w", err)
	}
	c.WorkloadIssuerURL = canonicalIssuer.String()
	jwksURL := c.WorkloadJWKSURL
	jwks, err := url.Parse(jwksURL)
	if err != nil || jwks.Scheme != "https" || jwks.Host == "" || jwks.User != nil || jwks.RawQuery != "" || jwks.Fragment != "" {
		return nil, errors.New("kit workload JWKS must be an explicit HTTPS URL")
	}
	if s.audit == nil {
		return nil, errors.New("kit workload provisioning requires audit logging")
	}
	if r.LifecycleTx == nil {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return nil, fmt.Errorf("provision kit workload: %w", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		r.LifecycleTx = tx
		binding, err := s.provisionKitWorkload(ctx, r, c, identity, gateway)
		if err != nil {
			return nil, fmt.Errorf("provision kit workload: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("provision kit workload: %w", err)
		}
		return binding, nil
	}
	db := r.LifecycleTx
	resolved, err := s.identities.ResolveRuntimeLocked(ctx, db, identity.OrganizationID, r.ProjectID, r.AssistantID)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	if resolved != identity {
		return nil, assistantidentity.ErrInvalidIdentity
	}
	// Held before the agent is checked and the issuer is locked: the assignment
	// written below names this agent, and a concurrent delete of the agent
	// withdraws the assignments it finds.
	if _, err := workloadrepo.New(db).LockAgentForAssignment(ctx, workloadrepo.LockAgentForAssignmentParams{OrganizationID: identity.OrganizationID, ID: identity.AgentID}); errors.Is(err, pgx.ErrNoRows) {
		return nil, assistantidentity.ErrInvalidIdentity
	} else if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}

	// Check the agent's own effective grants, never the initiating user's grants.
	// This path intentionally cannot add roles or inference permissions.
	agentPrincipal := urn.NewPrincipal(urn.PrincipalTypeAgent, identity.AgentID.String())
	agent, err := agents.ResolvePrincipal(ctx, db, identity.OrganizationID, agentPrincipal)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	if agents.DeriveLifecycle(agent) != agents.LifecycleActive || agent.OwnerReassignmentRequiredAt.Valid {
		return nil, assistantidentity.ErrInvalidIdentity
	}
	ownerPrincipals, eligible, err := runtimepolicy.ResolveEligibleUser(ctx, db, identity.OrganizationID, agent.OwnerUserID)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	if !eligible {
		return nil, assistantidentity.ErrInvalidIdentity
	}
	agentPolicy, err := runtimepolicy.LoadAgentPolicy(ctx, db, identity.OrganizationID, agentPrincipal)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	ownerPolicy, err := authz.LoadGrants(ctx, db, identity.OrganizationID, ownerPrincipals)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	if err := kitWorkloadInferenceAllowed(r.ProjectID, agentPolicy, ownerPolicy); err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	shared, err := usersessionsrepo.New(db).GetSharedUserSessionIssuerByID(ctx, c.MCPUserSessionIssuerID)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	if shared.ResolvedOrganizationID != identity.OrganizationID || (shared.UserSessionIssuer.ProjectID.Valid && shared.UserSessionIssuer.ProjectID.UUID != r.ProjectID) {
		return nil, ErrKitRuntimeBinding
	}
	audience, err := (authserver.Hosts{ServerURL: s.serverURL.String(), AuthenticationHostBaseURL: c.WorkloadIssuerBaseURL, PlatformHosts: nil}).SharedIssuerURL(shared.UserSessionIssuer)
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	generationHash := sha256.Sum256([]byte(gateway))
	generation := fmt.Sprintf("%x", generationHash[:16])
	admissionName := "kit-runtime-" + r.ID.String() + "-" + generation
	project := uuid.NullUUID{UUID: r.ProjectID, Valid: true}
	q := workloadrepo.New(db)
	if c.Environment == "local" || c.nativeIdentity != nil {
		// Serialize the external subject across projects before taking a project
		// lock. A project-only lock cannot protect the organization-wide history.
		key, err := json.Marshal([]string{"kit-local-subject", identity.OrganizationID, c.WorkloadIssuerURL, subject})
		if err != nil {
			return nil, fmt.Errorf("provision kit workload: %w", err)
		}
		if err := assistantrepo.New(db).LockKitLocalWorkloadSubject(ctx, string(key)); err != nil {
			return nil, fmt.Errorf("provision kit workload: %w", err)
		}
	}
	// The project row serializes creation across assistants sharing a cluster.
	// Issuer child writes additionally use the ordinary workload-policy row lock.
	if _, err := assistantrepo.New(db).LockProjectForKitWorkload(ctx, assistantrepo.LockProjectForKitWorkloadParams{ProjectID: r.ProjectID, OrganizationID: identity.OrganizationID}); err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	issuers, err := q.FindWorkloadIssuersByIssuer(ctx, workloadrepo.FindWorkloadIssuersByIssuerParams{OrganizationID: identity.OrganizationID, ProjectID: project, Issuers: canonicalIssuer.MatchCandidates()})
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	var issuer workloadrepo.WorkloadIssuer
	for _, candidate := range issuers {
		if candidate.ProjectID != project {
			continue
		}
		if issuer.ID != uuid.Nil || !kitOwnedWorkloadIssuer(candidate, c.WorkloadIssuerURL, jwksURL) {
			return nil, errors.New("kit workload issuer conflicts with existing policy")
		}
		issuer = candidate
	}
	if issuer.ID == uuid.Nil {
		issuer, err = q.CreateWorkloadIssuer(ctx, workloadrepo.CreateWorkloadIssuerParams{Description: pgtype.Text{String: "", Valid: false}, AllowWildcardAdmission: false, OrganizationID: identity.OrganizationID, ProjectID: project, Name: kitWorkloadIssuerName(c.WorkloadIssuerURL), Tags: []string{"kit-runtime"}, Issuer: c.WorkloadIssuerURL, JwksUri: jwksURL, AllowAssertionReuse: pgtype.Bool{Bool: true, Valid: true}})
		if err != nil {
			return nil, fmt.Errorf("provision kit workload: %w", err)
		}
		// Every assistant in the project shares this issuer, so its creation is
		// the runtime's, not the agent whose start happened to trigger it. That
		// agent is kept as provenance without implying it owns the issuer.
		if err := s.audit.LogWorkloadIssuerCreate(ctx, db, audit.LogWorkloadIssuerCreateEvent{ActorDisplayName: nil, ActorSlug: nil, OrganizationID: identity.OrganizationID, ProjectID: project, Actor: urn.NewSystemPrincipal("kit-runtime"), IssuerURN: urn.NewWorkloadIssuer(issuer.ID), IssuerName: issuer.Name, IssuerSnapshotAfter: kitWorkloadIssuerSnapshot(issuer), Metadata: map[string]any{"triggered_by": agentPrincipal.String()}}); err != nil {
			return nil, fmt.Errorf("provision kit workload: %w", err)
		}
	}
	if _, err := q.LockWorkloadIssuerForWrite(ctx, workloadrepo.LockWorkloadIssuerForWriteParams{OrganizationID: identity.OrganizationID, ID: issuer.ID}); err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	// Never rebind an externally verified subject, even after withdrawal or
	// issuer recreation. Old assertions and sessions can still be valid;
	// changing only metadata.Generation cannot distinguish them. Query all
	// historical issuer rows for this external issuer URL, not just its ID.
	used, err := q.WorkloadSubjectWasExactlyAdmitted(ctx, workloadrepo.WorkloadSubjectWasExactlyAdmittedParams{OrganizationID: identity.OrganizationID, Issuers: canonicalIssuer.MatchCandidates(), Subject: subject})
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	if used {
		return nil, errors.New("kit workload subjects cannot be reused; subject was already admitted")
	}
	assignments, err := q.GetWorkloadAgentAssignmentForSubject(ctx, workloadrepo.GetWorkloadAgentAssignmentForSubjectParams{OrganizationID: identity.OrganizationID, WorkloadIssuerID: issuer.ID, Subject: subject, MatchKind: "exact"})
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	for _, assignment := range assignments {
		if assignment.AgentID != identity.AgentID {
			return nil, errors.New("kit workload subject is assigned to another agent")
		}
	}
	// Not audited: every runtime start and teardown admits and withdraws its own
	// subject, so the entries would track runtime churn rather than anything a
	// person decided. Creating the shared issuer and withdrawing it are audited.
	_, err = q.CreateWorkloadAdmission(ctx, workloadrepo.CreateWorkloadAdmissionParams{OrganizationID: identity.OrganizationID, ProjectID: project, WorkloadIssuerID: issuer.ID, Subject: subject, MatchKind: "exact", Name: pgtype.Text{String: admissionName, Valid: true}, Tags: []string{"kit-runtime"}})
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}

	_, err = q.UpsertWorkloadAgentAssignment(ctx, workloadrepo.UpsertWorkloadAgentAssignmentParams{OrganizationID: identity.OrganizationID, WorkloadIssuerID: issuer.ID, Subject: subject, MatchKind: "exact", AgentID: identity.AgentID})
	if err != nil {
		return nil, fmt.Errorf("provision kit workload: %w", err)
	}
	return &KitWorkloadBinding{MCPProjectGateway: false, IssuerID: issuer.ID, Subject: subject, Identity: identity, ServiceAccount: sa, Audience: audience, Generation: generation}, nil
}

// revokeKitWorkload withdraws only this runtime's exact admission and assignment.
// It never deletes the shared issuer, the assistant's root binding or its agent.
func (s *ServiceCore) revokeKitWorkload(ctx context.Context, db assistantrepo.DBTX, r assistantRuntimeRecord) error {
	var metadata struct {
		Workload *KitWorkloadBinding `json:"workload"`
	}
	if len(r.BackendMetadataJSON) == 0 {
		return nil
	}
	if err := json.Unmarshal(r.BackendMetadataJSON, &metadata); err != nil {
		return fmt.Errorf("decode Kit workload binding: %w", err)
	}
	b := metadata.Workload
	if b == nil {
		return nil
	}
	if !kitWorkloadIdentityMatches(r, b.Identity) || b.IssuerID == uuid.Nil || b.Subject == "" || len(b.Generation) != 32 {
		return ErrKitRuntimeBinding
	}
	if _, ok := db.(pgx.Tx); !ok {
		tx, err := s.db.Begin(ctx)
		if err != nil {
			return fmt.Errorf("revoke kit workload: %w", err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if err := s.revokeKitWorkload(ctx, tx, r); err != nil {
			return fmt.Errorf("revoke kit workload: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit kit workload withdrawal: %w", err)
		}
		return nil
	}
	// Withdrawal must survive identity tombstoning. Authorize against durable
	// assistant tenancy, then the exact runtime-generation admission and agent
	// assignment below; never resolve or revive an active assistant binding.
	bound, err := assistantrepo.New(db).GetAssistantIgnoringDeleted(ctx, assistantrepo.GetAssistantIgnoringDeletedParams{ProjectID: r.ProjectID, AssistantID: r.AssistantID})
	if err != nil {
		return fmt.Errorf("revoke kit workload: %w", err)
	}
	if bound.OrganizationID != b.Identity.OrganizationID {
		return ErrKitRuntimeBinding
	}
	project := uuid.NullUUID{UUID: r.ProjectID, Valid: true}
	q := workloadrepo.New(db)
	issuer, err := q.GetWorkloadIssuer(ctx, workloadrepo.GetWorkloadIssuerParams{OrganizationID: b.Identity.OrganizationID, ProjectID: project, ID: b.IssuerID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("revoke kit workload: %w", err)
	}
	if issuer.ProjectID != project || issuer.Name != kitWorkloadIssuerName(issuer.Issuer) {
		return ErrKitRuntimeBinding
	}
	if _, err := q.LockWorkloadIssuerForWrite(ctx, workloadrepo.LockWorkloadIssuerForWriteParams{OrganizationID: b.Identity.OrganizationID, ID: b.IssuerID}); err != nil {
		return fmt.Errorf("revoke kit workload: %w", err)
	}
	assignments, err := q.GetWorkloadAgentAssignmentForSubject(ctx, workloadrepo.GetWorkloadAgentAssignmentForSubjectParams{OrganizationID: b.Identity.OrganizationID, WorkloadIssuerID: b.IssuerID, Subject: b.Subject, MatchKind: "exact"})
	if err != nil {
		return fmt.Errorf("revoke kit workload: %w", err)
	}
	for _, a := range assignments {
		if a.AgentID != b.Identity.AgentID {
			return ErrKitRuntimeBinding
		}
	}
	admissions, err := q.ListWorkloadAdmissions(ctx, workloadrepo.ListWorkloadAdmissionsParams{OrganizationID: b.Identity.OrganizationID, ProjectID: project})
	if err != nil {
		return fmt.Errorf("revoke kit workload: %w", err)
	}
	var owned []uuid.UUID
	for _, a := range admissions {
		if a.WorkloadIssuerID != b.IssuerID || a.Subject != b.Subject || a.MatchKind != "exact" {
			continue
		}
		if a.ProjectID != project || a.Name.String != "kit-runtime-"+r.ID.String()+"-"+b.Generation {
			return ErrKitRuntimeBinding
		}
		owned = append(owned, a.ID)
	}
	if len(owned) == 0 {
		return nil
	}
	// Runtimes started before admits stopped being audited have an admit in the
	// security log. Close those with a withdraw so the log does not show them as
	// still admitted.
	logged, err := securityevent.RuntimeAdmittedSubjects(ctx, db, b.Identity.OrganizationID, owned)
	if err != nil {
		return fmt.Errorf("revoke kit workload: %w", err)
	}
	for _, id := range owned {
		if logged[id] {
			if err := logLegacyKitWithdraw(ctx, db, b, issuer, id); err != nil {
				return fmt.Errorf("revoke kit workload: %w", err)
			}
		}
		if _, err := q.SoftDeleteWorkloadAdmission(ctx, workloadrepo.SoftDeleteWorkloadAdmissionParams{OrganizationID: b.Identity.OrganizationID, ProjectID: project, ID: id}); err != nil {
			return fmt.Errorf("revoke kit workload: %w", err)
		}
	}
	remaining, err := q.CountLiveAdmissionsForSubject(ctx, workloadrepo.CountLiveAdmissionsForSubjectParams{OrganizationID: b.Identity.OrganizationID, WorkloadIssuerID: b.IssuerID, Subject: b.Subject, MatchKind: "exact"})
	if err != nil {
		return fmt.Errorf("revoke kit workload: %w", err)
	}
	if remaining != 0 {
		return nil
	}
	_, err = q.SoftDeleteWorkloadAgentAssignmentForSubject(ctx, workloadrepo.SoftDeleteWorkloadAgentAssignmentForSubjectParams{OrganizationID: b.Identity.OrganizationID, WorkloadIssuerID: b.IssuerID, Subject: b.Subject, MatchKind: "exact"})
	if err != nil {
		return fmt.Errorf("withdraw kit workload assignment: %w", err)
	}
	return nil
}

func logLegacyKitWithdraw(ctx context.Context, db assistantrepo.DBTX, b *KitWorkloadBinding, issuer workloadrepo.WorkloadIssuer, admissionID uuid.UUID) error {
	admission, err := workloadrepo.New(db).GetWorkloadAdmission(ctx, workloadrepo.GetWorkloadAdmissionParams{OrganizationID: b.Identity.OrganizationID, ProjectID: issuer.ProjectID, ID: admissionID})
	if err != nil {
		return fmt.Errorf("read admission: %w", err)
	}
	// Read deleted agents too: a runtime is withdrawn after its agent is deleted.
	var agentName *string
	name, err := agentrepo.New(db).GetAgentNameIncludingDeleted(ctx, agentrepo.GetAgentNameIncludingDeletedParams{OrganizationID: b.Identity.OrganizationID, ID: b.Identity.AgentID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read agent name: %w", err)
	default:
		agentName = conv.PtrEmpty(name)
	}
	agentID := b.Identity.AgentID.String()
	err = securityevent.LogWorkloadAdmissionWithdraw(ctx, db, audit.LogWorkloadAdmissionWithdrawEvent{
		OrganizationID:       b.Identity.OrganizationID,
		ProjectID:            issuer.ProjectID,
		Actor:                urn.NewPrincipal(urn.PrincipalTypeAgent, agentID),
		ActorDisplayName:     agentName,
		ActorSlug:            nil,
		AdmissionURN:         urn.NewWorkloadAdmission(admission.ID),
		AdmissionDisplayName: admission.Subject,
		AdmissionSnapshotBefore: &audit.WorkloadAdmissionSnapshot{
			Issuer:          issuer.Issuer,
			IssuerName:      issuer.Name,
			Subject:         admission.Subject,
			MatchKind:       admission.MatchKind,
			Name:            admission.Name.String,
			Tags:            admission.Tags,
			AssignedAgentID: agentID,
			Tier:            "project",
		},
	})
	if err != nil {
		return fmt.Errorf("log withdraw: %w", err)
	}
	return nil
}

func kitWorkloadInferenceAllowed(project uuid.UUID, policies ...[]authz.Grant) error {
	if project == uuid.Nil || len(policies) != 2 {
		return ErrKitRuntimeBinding
	}
	for _, policy := range policies {
		allowed, err := authz.GrantsAuthorize(policy, authz.InferenceExecuteCheck(project.String()))
		if err != nil {
			return fmt.Errorf("check kit workload inference policy: %w", err)
		}
		if !allowed {
			return errors.New("kit assistant agent and owner both require inference:execute permission")
		}
	}
	return nil
}

func kitWorkloadIssuerSnapshot(row workloadrepo.WorkloadIssuer) *audit.WorkloadIssuerSnapshot {
	return &audit.WorkloadIssuerSnapshot{Name: row.Name, Issuer: row.Issuer, JwksURI: row.JwksUri, Description: row.Description.String, Tags: row.Tags, AllowWildcardAdmission: row.AllowWildcardAdmission, AllowAssertionReuse: row.AllowAssertionReuse.Valid && row.AllowAssertionReuse.Bool, Tier: "project"}
}

// Existing policy must retain the dedicated runtime ownership markers and exact
// operator trust settings. Never turn on assertion reuse on user-owned policy.
func kitOwnedWorkloadIssuer(issuer workloadrepo.WorkloadIssuer, externalIssuer, jwksURL string) bool {
	return issuer.Name == kitWorkloadIssuerName(externalIssuer) && slices.Equal(issuer.Tags, []string{"kit-runtime"}) && issuer.Issuer == externalIssuer && issuer.JwksUri == jwksURL && !issuer.AllowWildcardAdmission && issuer.AllowAssertionReuse.Valid && issuer.AllowAssertionReuse.Bool
}
