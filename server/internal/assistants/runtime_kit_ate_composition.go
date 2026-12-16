package assistants

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/speakeasy-api/gram/server/internal/assistantidentity"
	"github.com/speakeasy-api/gram/server/internal/assistants/ateclient"
	assistantrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/issuerurl"
	"github.com/speakeasy-api/gram/server/internal/usersessions/authserver"
	"github.com/speakeasy-api/gram/server/internal/usersessions/jwks"
	usersessionsrepo "github.com/speakeasy-api/gram/server/internal/usersessions/repo"
	workloadrepo "github.com/speakeasy-api/gram/server/internal/workloadpolicy/repo"
)

const (
	// maxATEDNSLabelLen is the RFC 1123 DNS-label length limit for ATE names.
	maxATEDNSLabelLen = 63

	// ateBrokerJWKSTimeout bounds startup verification that the ATE JWKS URL is reachable.
	ateBrokerJWKSTimeout = 10 * time.Second

	// ateLifecycleCommitTimeout bounds committing the lifecycle advisory transaction.
	ateLifecycleCommitTimeout = 30 * time.Second
)

// KitATECompositionConfig configures the ATE Kit v3 runtime backend.
type KitATECompositionConfig struct {
	KitLocalCompositionConfig

	// Enabled selects the ATE backend when true.
	Enabled           bool
	BootstrapSeedFile string

	// ClientConfig holds ATE control-plane and router connection settings.
	ClientConfig ateclient.Config

	// Atespace is the target ATE namespace.
	Atespace string

	// Template is the target ATE ActorTemplate base name (versioned by image digest).
	Template string

	// WorkerSelector holds the label selector applied to created ActorTemplates.
	WorkerSelector map[string]string

	// EgressHosts lists operator-approved extra DNS hostnames for actor egress.
	EgressHosts []string
	PublicHTTPS bool
}

type kitATEWorkloadIdentity struct {
	Atespace, ActorName string
}

var kitATENamePattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func validateKitATEComposition(c KitATECompositionConfig) error {
	if !c.Enabled {
		return errors.New("assistant ATE runtime is not enabled")
	}
	if len(c.Atespace) > maxATEDNSLabelLen || !kitATENamePattern.MatchString(c.Atespace) {
		return errors.New("assistant ATE requires an explicit DNS-label atespace name")
	}
	if len(c.Template) > maxATETemplateBaseLen || !kitATENamePattern.MatchString(c.Template) {
		return errors.New("assistant ATE requires an explicit DNS-label template base name (max 50 chars)")
	}
	if err := validateKitATEWorkerSelector(c.WorkerSelector); err != nil {
		return err
	}
	if c.nativeIdentity != nil || c.WorkloadSubject != "" || c.WorkloadAssertionFile != "" || c.Network != "" || c.ExtraCACertFile != "" || c.AllowInsecureInference {
		return errors.New("assistant ATE rejects GKE identity, operator assertions, and local network or TLS overrides")
	}
	if _, err := kitATEImageDigest(c.Image); err != nil {
		return err
	}
	return validateKitWorkloadConfig(c.KitLocalCompositionConfig)
}

// InstallKitATERuntime installs only the version-3 dispatch branch. The backend
// creates actors lazily when the thread is known, not during Ensure.
func (s *ServiceCore) InstallKitATERuntime(ctx context.Context, c KitATECompositionConfig) error {
	if err := validateKitATEComposition(c); err != nil {
		return err
	}
	if s.guardianPolicy == nil || s.chatWriter == nil || s.assistantTokens == nil || s.encryptionClient == nil {
		return errors.New("ATE requires guarded HTTP, transcript, inference, and encrypted gateway credential services")
	}
	seed, err := os.ReadFile(c.BootstrapSeedFile)
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("ATE requires a dedicated 32-byte bootstrap signing seed file")
	}
	c.ClientConfig.Atespace = c.Atespace
	client, err := ateclient.New(ctx, c.ClientConfig)
	if err != nil {
		return fmt.Errorf("create ATE control client: %w", err)
	}

	backend, err := NewKitATERuntimeBackend(KitATERuntimeConfig{
		SigningKey:         ed25519.NewKeyFromSeed(seed),
		Interrupt:          s.requestKitInterrupt,
		VerifyBroker:       func(ctx context.Context) error { return s.validateKitATEBrokerKeys(ctx, c.WorkloadJWKSURL) },
		Image:              c.Image,
		Atespace:           c.Atespace,
		Template:           c.Template,
		WorkerSelector:     c.WorkerSelector,
		ServerURL:          s.serverURL,
		Client:             client,
		EgressHosts:        c.EgressHosts,
		PublicHTTPS:        c.PublicHTTPS,
		Bootstrap:          s.kitATECompositionBootstrap(c),
		Token:              s.kitATEToken,
		Protocol:           s.kitATEProtocolFactory(c),
		Lifecycle:          s.kitATELifecycle,
		Revoke:             s.kitATERevoke,
		CheckSettled:       s.kitATECheckSettled,
		HelperPollInterval: 0,
	})
	if err != nil {
		_ = client.Close()
		return err
	}

	if err := s.installKitRuntime(backend); err != nil {
		_ = client.Close()
		return err
	}

	s.newAssistantRuntimeEligible = func(ctx context.Context, tx pgx.Tx, assistant assistantRecord) (bool, error) {
		gateway, _, err := s.kitProjectGateway(ctx, tx, assistant, c.OrgHosts)
		if errors.Is(err, errKitMCPIneligible) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return backend.approvedGateway(gateway), nil
	}
	return nil
}

// kitATEActorToken derives a per-thread ACP credential from the encrypted
// runtime generation secret. Actor names are never reused after deletion.
func kitATEActorToken(root, threadID string) string {
	mac := hmac.New(sha256.New, []byte(root))
	_, _ = mac.Write([]byte("speakeasy-kit-ate-actor-v1\x00" + threadID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Use the broker's resolver without private-CA or internal-network overrides.
// A successful control-plane TLS connection does not establish broker trust.
func (s *ServiceCore) validateKitATEBrokerKeys(ctx context.Context, raw string) error {
	source, err := jwks.NewRemoteSource(raw)
	if err != nil {
		return fmt.Errorf("configure ATE broker JWKS: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, ateBrokerJWKSTimeout)
	defer cancel()
	resolver := jwks.NewResolver(s.guardianPolicy, noop.NewMeterProvider(), s.logger)
	var initialCache jwks.CacheState
	if _, err := resolver.Resolve(ctx, source, initialCache); err != nil {
		return fmt.Errorf("ATE JWKS must be reachable through the broker's public HTTPS trust path: %w", err)
	}
	return nil
}

func (s *ServiceCore) kitATERevoke(ctx context.Context, r assistantRuntimeRecord, binding *KitWorkloadBinding) error {
	if binding == nil || r.LifecycleTx == nil {
		return ErrKitRuntimeBinding
	}
	raw, err := json.Marshal(struct {
		Workload *KitWorkloadBinding `json:"workload"`
	}{binding})
	if err != nil {
		return fmt.Errorf("encode ATE workload revocation: %w", err)
	}
	r.BackendMetadataJSON = raw
	return s.revokeKitWorkload(ctx, r.LifecycleTx, r)
}

func (k *KitATERuntimeBackend) CheckpointIdleRuntime(ctx context.Context, r assistantRuntimeRecord) error {
	return k.config.Lifecycle(ctx, r, func(ctx context.Context, locked assistantRuntimeRecord) error {
		complete, err := k.checkpointIdleThreads(ctx, locked, time.Now().Add(-runtimeIdleSweepGrace))
		if err != nil {
			return err
		}
		if !complete {
			return errRuntimeSwitchBusy
		}
		return nil
	})
}

// checkpointIdleThreads runs under the assistant admission fence. A partial
// checkpoint must not clear the shared warm window or acknowledge a full Stop.
func (k *KitATERuntimeBackend) checkpointIdleThreads(ctx context.Context, r assistantRuntimeRecord, cutoff time.Time) (bool, error) {
	if r.LifecycleTx == nil || r.Retired {
		return false, ErrKitRuntimeBinding
	}
	m, err := k.metadata(r)
	if err != nil {
		return false, err
	}
	idle, err := assistantrepo.New(r.LifecycleTx).ListIdleATEThreads(ctx, assistantrepo.ListIdleATEThreadsParams{
		ProjectID: r.ProjectID, AssistantID: r.AssistantID, IdleBefore: pgtype.Timestamptz{Time: cutoff, Valid: true, InfinityModifier: pgtype.Finite},
	})
	if err != nil {
		return false, fmt.Errorf("read ATE thread checkpoint eligibility: %w", err)
	}
	eligible := make(map[string]bool, len(idle))
	for _, thread := range idle {
		eligible[thread.String()] = true
	}
	complete, changed := true, false
	var failures []error
	for id, t := range m.Threads {
		if t.Checkpointed {
			continue
		}
		if !eligible[id] || t.WarmUntil.After(cutoff) {
			complete = false
			continue
		}
		if err := k.suspendThread(ctx, r, id, t, &m, false); err != nil {
			failures = append(failures, err)
			continue
		}
		// Settlement may have retired an incomplete or lost actor.
		t = m.Threads[id]
		t.Checkpointed = true
		m.Threads[id] = t
		changed = true
	}
	if changed {
		if err := saveKitATEMetadata(ctx, m); err != nil {
			return false, err
		}
	}
	return complete && len(failures) == 0, errors.Join(failures...)
}

func (s *ServiceCore) kitATECheckSettled(ctx context.Context, r assistantRuntimeRecord) error {
	if r.LifecycleTx == nil || r.RuntimeVersion != 3 || r.Backend != runtimeBackendATE {
		return ErrKitRuntimeBinding
	}
	busy, err := assistantrepo.New(r.LifecycleTx).AssistantHasUnsettledEvents(ctx, assistantrepo.AssistantHasUnsettledEventsParams{
		ProjectID:   r.ProjectID,
		AssistantID: r.AssistantID,
	})
	if err != nil {
		return fmt.Errorf("check ATE unsettled events and wakes: %w", err)
	}
	if !busy.Valid || busy.Bool {
		return errors.New("ATE suspension requires settled assistant events and wakes")
	}
	return nil
}

func (s *ServiceCore) validateKitATEBootstrapWorkload(ctx context.Context, r assistantRuntimeRecord, c KitLocalCompositionConfig, b *KitWorkloadBinding, identity assistantidentity.RuntimeIdentity, gateway string) error {
	if c.ateIdentity == nil || r.LifecycleTx == nil || !kitWorkloadIdentityMatches(r, b.Identity) || b.Identity != identity || b.IssuerID == uuid.Nil {
		return ErrKitRuntimeBinding
	}
	subject, _, err := kitWorkloadSubject(r, c, gateway)
	if err != nil || subject != b.Subject {
		return ErrKitRuntimeBinding
	}
	digest := sha256.Sum256([]byte(gateway))
	if b.Generation != fmt.Sprintf("%x", digest[:16]) {
		return ErrKitRuntimeBinding
	}

	project := uuid.NullUUID{UUID: r.ProjectID, Valid: true}
	q := workloadrepo.New(r.LifecycleTx)
	issuer, err := q.GetWorkloadIssuer(ctx, workloadrepo.GetWorkloadIssuerParams{
		OrganizationID: identity.OrganizationID,
		ProjectID:      project,
		ID:             b.IssuerID,
	})
	if err != nil {
		return fmt.Errorf("load recovered ATE workload issuer: %w", err)
	}
	canonicalIssuer, err := issuerurl.ParseHTTPSOnly(c.WorkloadIssuerURL)
	if err != nil {
		return fmt.Errorf("canonicalize recovered ATE workload issuer: %w", err)
	}
	if issuer.ProjectID != project || !kitOwnedWorkloadIssuer(issuer, canonicalIssuer.String(), c.WorkloadJWKSURL) {
		return ErrKitRuntimeBinding
	}

	admissions, err := q.ListWorkloadAdmissions(ctx, workloadrepo.ListWorkloadAdmissionsParams{
		OrganizationID: identity.OrganizationID,
		ProjectID:      project,
	})
	if err != nil {
		return fmt.Errorf("load recovered ATE admissions: %w", err)
	}
	admitted := false
	for _, a := range admissions {
		if a.WorkloadIssuerID == b.IssuerID && a.Subject == b.Subject && a.MatchKind == "exact" && a.ProjectID == project && a.Name.String == "kit-runtime-"+r.ID.String()+"-"+b.Generation {
			admitted = true
		}
	}
	if !admitted {
		return ErrKitRuntimeBinding
	}

	assignments, err := q.GetWorkloadAgentAssignmentForSubject(ctx, workloadrepo.GetWorkloadAgentAssignmentForSubjectParams{
		OrganizationID:   identity.OrganizationID,
		WorkloadIssuerID: b.IssuerID,
		Subject:          b.Subject,
		MatchKind:        "exact",
	})
	if err != nil {
		return fmt.Errorf("load recovered ATE agent assignments: %w", err)
	}
	if len(assignments) == 0 {
		return ErrKitRuntimeBinding
	}
	for _, assignment := range assignments {
		if assignment.AgentID != identity.AgentID {
			return ErrKitRuntimeBinding
		}
	}

	shared, err := usersessionsrepo.New(r.LifecycleTx).GetSharedUserSessionIssuerByID(ctx, c.MCPUserSessionIssuerID)
	if err != nil {
		return fmt.Errorf("load recovered ATE broker issuer: %w", err)
	}
	if shared.ResolvedOrganizationID != identity.OrganizationID || (shared.UserSessionIssuer.ProjectID.Valid && shared.UserSessionIssuer.ProjectID.UUID != r.ProjectID) {
		return ErrKitRuntimeBinding
	}
	audience, err := (authserver.Hosts{
		ServerURL:                 s.serverURL.String(),
		AuthenticationHostBaseURL: c.WorkloadIssuerBaseURL,
		PlatformHosts:             nil,
	}).SharedIssuerURL(shared.UserSessionIssuer)
	if err != nil {
		return fmt.Errorf("resolve recovered ATE broker audience: %w", err)
	}
	if b.Audience != audience {
		return ErrKitRuntimeBinding
	}
	return nil
}

const ateOperationTimeout = 12 * time.Minute

func extendATEFence(ctx context.Context, tx pgx.Tx) error {
	if err := assistantrepo.New(tx).ExtendATETransactionIdleTimeout(ctx); err != nil {
		return fmt.Errorf("extend ATE lifecycle fence: %w", err)
	}
	return nil
}

func (s *ServiceCore) kitATELifecycle(ctx context.Context, r assistantRuntimeRecord, operation func(context.Context, assistantRuntimeRecord) error) error {
	ctx, stop := context.WithTimeout(ctx, ateOperationTimeout)
	defer stop()
	if r.LifecycleTx != nil {
		if _, ok := ctx.Value(kitAdmissionProgressKey{}).(kitAdmissionProgressWriter); !ok {
			return ErrKitRuntimeBinding
		}
		if err := extendATEFence(ctx, r.LifecycleTx); err != nil {
			return err
		}
		return operation(ctx, r)
	}
	if existing, ok := ctx.Value(kitLifecycleTxKey{}).(pgx.Tx); ok {
		r.LifecycleTx = existing
		if err := extendATEFence(ctx, r.LifecycleTx); err != nil {
			return err
		}
		return operation(ctx, r)
	}

	tx, release, err := beginKitLifecycleTransaction(ctx, s.db, r.AssistantID.String())
	if err != nil {
		return fmt.Errorf("begin Kit ATE lifecycle: %w", err)
	}
	defer release()
	if err := extendATEFence(ctx, tx); err != nil {
		return err
	}

	q := assistantrepo.New(tx)
	row, err := q.GetAssistantRuntime(ctx, assistantrepo.GetAssistantRuntimeParams{ProjectID: r.ProjectID, ID: r.ID})
	if err != nil {
		return fmt.Errorf("reload Kit ATE lifecycle: %w", err)
	}
	if row.AssistantID != r.AssistantID || row.RuntimeVersion != 3 || row.Backend != runtimeBackendATE {
		return ErrKitRuntimeBinding
	}
	r.RuntimeVersion, r.Backend, r.State = row.RuntimeVersion, row.Backend, row.State
	r.BackendMetadataJSON, r.WarmUntil, r.LifecycleTx = row.BackendMetadataJson, row.WarmUntil, tx

	assistant, err := q.GetAssistantIgnoringDeleted(ctx, assistantrepo.GetAssistantIgnoringDeletedParams{
		AssistantID: r.AssistantID,
		ProjectID:   r.ProjectID,
	})
	if err != nil {
		return fmt.Errorf("read Kit ATE lifecycle assistant: %w", err)
	}
	r.Retired = row.Ended || row.Deleted || assistant.DeletedAt.Valid

	ctx = context.WithValue(ctx, runtimeSwitchQueriesKey{}, q)
	ctx = context.WithValue(ctx, kitLifecycleTxKey{}, r.LifecycleTx)
	ctx = context.WithValue(ctx, kitAdmissionProgressKey{}, kitAdmissionProgressWriter(func(progressCtx context.Context, raw []byte) error {
		if err := q.UpdateAssistantRuntimeMetadata(progressCtx, assistantrepo.UpdateAssistantRuntimeMetadataParams{
			ProjectID:           r.ProjectID,
			RuntimeID:           r.ID,
			BackendMetadataJson: raw,
		}); err != nil {
			return fmt.Errorf("update Kit ATE admission progress: %w", err)
		}
		if err := tx.Publish(progressCtx); err != nil {
			return err
		}
		return extendATEFence(progressCtx, tx)
	}))

	operationErr := operation(ctx, r)
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ateLifecycleCommitTimeout)
	defer cancel()
	if err := tx.Commit(commitCtx); err != nil {
		return errors.Join(operationErr, fmt.Errorf("commit Kit ATE lifecycle: %w", err))
	}
	return operationErr
}

func (s *ServiceCore) kitATEToken(ctx context.Context, r assistantRuntimeRecord, threadID uuid.UUID) (string, error) {
	if threadID == uuid.Nil || r.LifecycleTx == nil {
		return "", ErrKitRuntimeBinding
	}
	root, err := s.loadKitGatewayTokenAlreadyLocked(ctx, r)
	if errors.Is(err, ErrKitGatewayTokenNotFound) {
		root, err = s.rotateKitGatewayTokenAlreadyLocked(ctx, r)
	}
	if err != nil {
		return "", err
	}
	var meta kitATEMetadata
	if err := json.Unmarshal(r.BackendMetadataJSON, &meta); err != nil {
		return "", ErrKitRuntimeBinding
	}
	actor := meta.Threads[threadID.String()]
	if actor.ActorUID == "" || actor.ActorName != kitATEGenerationName(r, threadID, actor.Generation) {
		return "", ErrKitRuntimeBinding
	}
	return kitATEActorToken(root, actor.ActorName), nil
}

func (s *ServiceCore) kitATECompositionBootstrap(c KitATECompositionConfig) func(context.Context, assistantRuntimeRecord, uuid.UUID, string) (KitLocalBootstrap, error) {
	return func(ctx context.Context, r assistantRuntimeRecord, threadID uuid.UUID, actorName string) (KitLocalBootstrap, error) {
		if threadID == uuid.Nil || len(actorName) > maxATEDNSLabelLen || !kitATENamePattern.MatchString(actorName) {
			return KitLocalBootstrap{}, ErrKitRuntimeBinding
		}
		if r.LifecycleTx == nil {
			return KitLocalBootstrap{}, errors.New("ATE bootstrap requires the runtime lifecycle lock")
		}
		token, err := s.kitATEToken(ctx, r, threadID)
		if err != nil {
			return KitLocalBootstrap{}, err
		}

		local := c.KitLocalCompositionConfig
		var metadata kitATEMetadata
		if err := json.Unmarshal(r.BackendMetadataJSON, &metadata); err != nil || metadata.RuntimeID != r.ID || metadata.AssistantID != r.AssistantID || metadata.ProjectID != r.ProjectID || metadata.Atespace != c.Atespace || metadata.Template != c.Template {
			return KitLocalBootstrap{}, ErrKitRuntimeBinding
		}
		if prior, ok := metadata.Threads[threadID.String()]; ok && prior.Workload != nil {
			if prior.ActorName != actorName || prior.ActorUID == "" {
				return KitLocalBootstrap{}, ErrKitRuntimeBinding
			}
			local.bootstrapWorkload = prior.Workload
		}
		local.ateIdentity = &kitATEWorkloadIdentity{Atespace: c.Atespace, ActorName: actorName}
		local.bootstrapGatewayToken = token
		return s.kitCompositionBootstrap(ctx, r, local)
	}
}

func (s *ServiceCore) kitATEProtocolFactory(c KitATECompositionConfig) func(context.Context, assistantRuntimeRecord, uuid.UUID, string, *url.URL, *guardian.HTTPClient, string) (runtimeProtocol, error) {
	projector := NewKitTranscriptProjector(s.db, s.chatWriter, c.TurnStream, func(ctx context.Context, tx pgx.Tx, b KitTranscriptBinding) error {
		bound, err := s.ValidateKitRuntimeSessionInTx(ctx, tx, kitRuntimeSessionKey{
			ProjectID:   b.ProjectID,
			AssistantID: b.AssistantID,
			RuntimeID:   b.RuntimeID,
			ThreadID:    b.ThreadID,
		}, b.SessionID)
		if err != nil {
			return err
		}
		if bound.ChatID != b.ChatID {
			return ErrKitRuntimeBinding
		}
		return nil
	})
	return func(ctx context.Context, r assistantRuntimeRecord, threadID uuid.UUID, actorName string, endpoint *url.URL, client *guardian.HTTPClient, token string) (runtimeProtocol, error) {
		if threadID == uuid.Nil || actorName == "" || endpoint == nil || endpoint.Path != "/acp" || client == nil || token == "" {
			return nil, ErrKitRuntimeBinding
		}
		p, err := NewKitRuntimeProtocol(KitRuntimeProtocolConfig{
			Core:         s,
			Endpoint:     endpoint,
			HTTPClient:   client,
			Projector:    projector,
			CWD:          KitWorkspacePath,
			GatewayToken: token,
		})
		if err != nil {
			return nil, err
		}
		return &kitConfiguredRuntimeProtocol{KitRuntimeProtocol: p}, nil
	}
}
