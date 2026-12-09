package authz

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	accessrepo "github.com/speakeasy-api/gram/server/internal/access/repo"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// PrincipalCredentialAdmission contains independently loaded policy sets from
// authoritative credential admission. Policies must not be cached across requests.
type PrincipalCredentialAdmission struct {
	OwnerUserID string
	Credential  []Grant
	Agent       []Grant
	Owner       []Grant
	// Authorizer is the user the credential acts for and that user's live
	// policy. It binds $represented_user in every policy above.
	Authorizer RepresentedUserPolicy
	// LegacyAuthCeiling is set when Credential predates version 5 and its
	// auth client ceiling was derived from server access.
	LegacyAuthCeiling bool
}

// PrincipalCredentialAdmitter supplies application-owned credential admission
// without making the generic authorization engine depend on agent policy.
type PrincipalCredentialAdmitter func(context.Context, *pgxpool.Pool) (PrincipalCredentialAdmission, error)

// AdmitPrincipalCredential fails closed unless application-owned admission is
// configured and succeeds, then preserves R, A, and O as independent policies.
func (e *Engine) AdmitPrincipalCredential(ctx context.Context) (context.Context, error) {
	if e.admitPrincipalCredential == nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	admission, err := e.admitPrincipalCredential(ctx, e.db)
	if err != nil {
		return ctx, err
	}
	return applyPrincipalCredentialAdmission(ctx, admission)
}

// PrincipalCredentialDBTXAdmitter admits credentials on a caller-owned snapshot.
type PrincipalCredentialDBTXAdmitter func(context.Context, accessrepo.DBTX) (PrincipalCredentialAdmission, error)

// AdmitPrincipalCredentialWithDBTX fails closed without transaction-bound admission.
func (e *Engine) AdmitPrincipalCredentialWithDBTX(ctx context.Context, db accessrepo.DBTX) (context.Context, error) {
	if e.admitPrincipalCredentialWithDBTX == nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	admission, err := e.admitPrincipalCredentialWithDBTX(ctx, db)
	if err != nil {
		return ctx, err
	}
	return applyPrincipalCredentialAdmission(ctx, admission)
}

func applyPrincipalCredentialAdmission(ctx context.Context, admission PrincipalCredentialAdmission) (context.Context, error) {
	if admission.OwnerUserID == "" || admission.Authorizer.UserID == "" {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	ctx = contextvalues.WithPrincipalCredentialOwner(ctx, admission.OwnerUserID)
	return admittedPoliciesToContext(ctx, admission.Authorizer, admission.LegacyAuthCeiling, callerPolicy(admission.Credential), callerPolicy(admission.Agent), ownerPolicy(admission.Owner)), nil
}

// WorkloadSessionAdmission contains the policy sets a workload session acts
// under, loaded independently and never cached across requests.
//
// Each operation must satisfy the immutable session ceiling, the assigned
// agent's live policy, and the current owner's live effective permissions.
type WorkloadSessionAdmission struct {
	// AgentPrincipal is the agent the workload inherited from. Admission
	// refuses a result that names none.
	AgentPrincipal string

	// OwnerUserID currently owns that agent and supplies the owner policy.
	OwnerUserID string

	// Ceiling is the session's immutable policy R, fixed at issuance.
	Ceiling []Grant

	// Agent is the assigned agent's live policy A.
	Agent []Grant

	// Owner is the current owner's live effective policy O.
	Owner []Grant

	// LegacyAuthCeiling is set when Ceiling predates version 5 and its auth
	// client ceiling was derived from server access.
	LegacyAuthCeiling bool
}

// WorkloadSessionAdmitter supplies application-owned workload admission without
// making the generic authorization engine depend on agent policy.
type WorkloadSessionAdmitter func(context.Context, *pgxpool.Pool) (WorkloadSessionAdmission, error)

// AdmitWorkloadSession fails closed unless application-owned admission is
// configured and succeeds, then preserves R, A, and O as independent policies.
func (e *Engine) AdmitWorkloadSession(ctx context.Context) (context.Context, error) {
	if e.admitWorkloadSession == nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	admission, err := e.admitWorkloadSession(ctx, e.db)
	if err != nil {
		return ctx, err
	}
	return withWorkloadSessionAdmission(ctx, admission)
}

// WorkloadSessionTxAdmitter admits workload sessions on a caller-owned transaction.
type WorkloadSessionTxAdmitter func(context.Context, pgx.Tx) (WorkloadSessionAdmission, error)

// AdmitWorkloadSessionInTx fails closed without transaction-bound admission.
// The caller owns a REPEATABLE READ or SERIALIZABLE transaction and its lifecycle.
// This never falls back to pool-backed admission while the transaction is held.
func (e *Engine) AdmitWorkloadSessionInTx(ctx context.Context, tx pgx.Tx) (context.Context, error) {
	if e.admitWorkloadSessionInTx == nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	admission, err := e.admitWorkloadSessionInTx(ctx, tx)
	if err != nil {
		return ctx, err
	}
	return withWorkloadSessionAdmission(ctx, admission)
}

// withWorkloadSessionAdmission installs a freshly verified, application-owned
// admission, including all three independent policy sets. Callers must never
// supply cached or client-controlled admission results.
func withWorkloadSessionAdmission(ctx context.Context, admission WorkloadSessionAdmission) (context.Context, error) {
	// An admission naming no agent authorizes nothing. Checked here as well as
	// in the admitter so a future admitter cannot widen the boundary by
	// returning a zero value.
	if admission.AgentPrincipal == "" || admission.OwnerUserID == "" {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	principal, err := urn.ParsePrincipal(admission.AgentPrincipal)
	if err != nil || principal.Type != urn.PrincipalTypeAgent {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	agentID, err := uuid.Parse(principal.ID)
	if err != nil || agentID == uuid.Nil {
		return ctx, oops.C(oops.CodeUnauthorized)
	}
	ctx = context.WithValue(ctx, admittedWorkloadAgentKey{}, agentID)
	ctx = context.WithValue(ctx, admittedWorkloadOwnerKey{}, admission.OwnerUserID)
	// Record the agent whose policy was admitted, so every later use reads this
	// one value instead of resolving the assignment again.
	ctx = contextvalues.WithWorkloadAgent(ctx, principal)
	ctx = contextvalues.WithPrincipalCredentialOwner(ctx, admission.OwnerUserID)
	return admittedPoliciesToContext(ctx, RepresentedUserPolicy{UserID: "", Policy: nil}, admission.LegacyAuthCeiling, callerPolicy(admission.Ceiling), callerPolicy(admission.Agent), ownerPolicy(admission.Owner)), nil
}

// AdmittedWorkloadAgent returns the agent resolved by live workload admission,
// not an identity inferred from the credential owner or caller input.
func AdmittedWorkloadAgent(ctx context.Context) (uuid.UUID, bool) {
	id, ok := ctx.Value(admittedWorkloadAgentKey{}).(uuid.UUID)
	return id, ok && id != uuid.Nil
}

type admittedWorkloadAgentKey struct{}

// AdmittedWorkloadOwner returns the current owner loaded by live workload
// admission. It is kept independently of credential provenance because a
// workload session is no longer carrying its original principal credential.
func AdmittedWorkloadOwner(ctx context.Context) (string, bool) {
	owner, ok := ctx.Value(admittedWorkloadOwnerKey{}).(string)
	return owner, ok && owner != ""
}

type admittedWorkloadOwnerKey struct{}
