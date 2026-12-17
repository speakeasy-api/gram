package triggers

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5/pgxpool"
	webhooksv1 "github.com/speakeasy-api/gram/infra/gen/gram/webhooks/v1"
	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/cache"
	"github.com/speakeasy-api/gram/server/internal/outbox/events"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// OrganizationSuspensionHandler reconciles committed access and suspension audits. Returning an
// error leaves the existing webhook subscription responsible for durable retry.
// No workflow is started per event, and no shared schedules are enumerated.
type OrganizationSuspensionHandler struct {
	reconcileMu    sync.Mutex
	cleanupCursors map[string]uuid.UUID
	logger         *slog.Logger
	db             *pgxpool.Pool
	temporalEnv    *tenv.Environment
}

func NewOrganizationSuspensionHandler(logger *slog.Logger, db *pgxpool.Pool, temporalEnv *tenv.Environment) *OrganizationSuspensionHandler {
	return &OrganizationSuspensionHandler{reconcileMu: sync.Mutex{}, logger: logger, db: db, temporalEnv: temporalEnv, cleanupCursors: make(map[string]uuid.UUID)}
}

func (h *OrganizationSuspensionHandler) Handle(ctx context.Context, event *webhooksv1.Event, _ gcp.MessageMetadata) error {
	if event == nil || (event.GetEventType() != string(events.OrganizationAccessV1.EventType()) && event.GetEventType() != string(events.TriggerInstanceV1.EventType())) {
		return nil
	}
	var payload events.AuditLogCreatedPayloadV1
	if err := json.Unmarshal(event.GetPayload(), &payload); err != nil {
		h.logger.ErrorContext(ctx, "dropping unreadable organization suspension event", attr.SlogError(err))
		return nil
	}
	orgID := event.GetOrganizationId()
	if orgID == "" || payload.OrganizationID != orgID {
		h.logger.ErrorContext(ctx, "dropping mismatched organization suspension event")
		return nil
	}
	switch event.GetEventType() {
	case string(events.OrganizationAccessV1.EventType()):
		if audit.Action(payload.Action) != audit.ActionOrganizationDisabled && audit.Action(payload.Action) != audit.ActionOrganizationDisabledByMembershipCap {
			return nil
		}
		var snapshot audit.OrganizationAccessSnapshot
		if payload.SubjectID != orgID || payload.SubjectType != "organization" || json.Unmarshal(payload.AfterSnapshot, &snapshot) != nil || snapshot.DisabledAt == nil {
			h.logger.ErrorContext(ctx, "dropping invalid organization suspension snapshot")
			return nil
		}
	case string(events.TriggerInstanceV1.EventType()):
		// A repeated disable can retire historical triggers without changing
		// access. Their transactional audit is the durable cleanup wakeup;
		// do not manufacture a second organization-disable audit.
		var snapshot struct {
			ID        string `json:"ID"`
			ProjectID string `json:"ProjectID"`
			Status    string `json:"Status"`
		}
		if audit.Action(payload.Action) != audit.ActionTriggerInstanceUpdate || payload.SubjectType != "trigger_instance" || json.Unmarshal(payload.AfterSnapshot, &snapshot) != nil || snapshot.Status != StatusSuspended || snapshot.ID != payload.SubjectID || !payload.ProjectID.Valid || snapshot.ProjectID != payload.ProjectID.UUID.String() {
			return nil
		}
	}
	// Disablement already committed terminal trigger identities. Cleanup must keep
	// retrying those IDs even if access was restored or disabled again meanwhile.
	// No metadata lock or current-episode check is needed: replacements use new IDs.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Reconciliation needs no dispatch, credentials, or webhook integrations.
	app := &App{
		identities:           nil,
		msteamsGuard:         nil,
		logger:               h.logger,
		db:                   h.db,
		repo:                 triggerrepo.New(h.db),
		envLoader:            nil,
		deliveryLogger:       nil,
		temporalEnv:          h.temporalEnv,
		serverURL:            nil,
		siteURL:              nil,
		platformHosts:        nil,
		dispatchers:          nil,
		audit:                nil,
		slackClient:          nil,
		speakeasySlackTokens: nil,
		slackAppAuthClients:  nil,
		cache:                nil,
		slackBotIdentities:   cache.TypedCacheObject[slackBotIdentity]{},
	}
	if err := app.SuspendOrganization(ctx, orgID); err != nil {
		return fmt.Errorf("reconcile organization suspension: %w", err)
	}
	return nil
}
