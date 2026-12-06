package external

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"

	"github.com/workos/workos-go/v6/pkg/webhooks"
	"go.opentelemetry.io/otel/trace"
	goahttp "goa.design/goa/v3/http"
	goapkg "goa.design/goa/v3/pkg"

	gen "github.com/speakeasy-api/gram/server/gen/external"
	srv "github.com/speakeasy-api/gram/server/gen/http/external/server"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/background"
	"github.com/speakeasy-api/gram/server/internal/middleware"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/workos"
)

// WebhookHandler is the Goa service implementation for the WorkOS webhook endpoint.
type WebhookHandler struct {
	logger         *slog.Logger
	tracer         trace.Tracer
	webhooksClient *webhooks.Client
	temporalEnv    *tenv.Environment
}

func NewWebhookHandler(
	logger *slog.Logger,
	tracerProvider trace.TracerProvider,
	webhooksClient *webhooks.Client,
	temporalEnv *tenv.Environment,
) *WebhookHandler {
	return &WebhookHandler{
		logger:         logger,
		tracer:         tracerProvider.Tracer("workos"),
		webhooksClient: webhooksClient,
		temporalEnv:    temporalEnv,
	}
}

var _ gen.Service = (*WebhookHandler)(nil)

// oopsFormatter restores the correct HTTP status code on errors that passed
// through MapErrors(). MapErrors converts ShareableError → goa.ServiceError
// with fault=false/temporary=false, which Goa would otherwise default to 400.
// The ServiceError.Name is the oops.Code string, so we remap via StatusCodes.
func oopsFormatter(ctx context.Context, err error) goahttp.Statuser {
	if se, ok := errors.AsType[*goapkg.ServiceError](err); ok {
		if status, ok := oops.StatusCodes[oops.Code(se.Name)]; ok {
			return &staticStatus{status}
		}
	}
	return nil
}

type staticStatus struct{ code int }

func (s *staticStatus) StatusCode() int { return s.code }

func AttachWebhookHandler(mux goahttp.Muxer, h *WebhookHandler) {
	endpoints := gen.NewEndpoints(h)
	endpoints.Use(middleware.MapErrors())
	endpoints.Use(middleware.TraceMethods(h.tracer))
	srv.Mount(mux, srv.New(endpoints, mux, goahttp.RequestDecoder, goahttp.ResponseEncoder, nil, oopsFormatter))
}

// webhookEventData is the relevant subset of the `data` field on a WorkOS
// webhook payload. ID and OrganizationID are populated differently per event
// type; see parseOrganizationID for the mapping.
type webhookEventData struct {
	ID             string                 `json:"id"`
	OrganizationID string                 `json:"organization_id"`
	User           webhookDirectoryEntity `json:"user"`
	Group          webhookDirectoryEntity `json:"group"`
	// OrganizationDomain is set on organization_domain.* events, which nest
	// the domain object instead of carrying organization_id at the top level.
	OrganizationDomain webhookDirectoryEntity `json:"organization_domain"`
}

type webhookDirectoryEntity struct {
	ID             string `json:"id"`
	OrganizationID string `json:"organization_id"`
}

type webhookEvent struct {
	Event string           `json:"event"`
	Data  webhookEventData `json:"data"`
}

func (h *WebhookHandler) ReceiveWorkOSWebhook(ctx context.Context, payload *gen.ReceiveWorkOSWebhookPayload, body io.ReadCloser) error {
	defer o11y.NoLogDefer(func() error { return body.Close() })

	if payload.WorkosSignature == nil || *payload.WorkosSignature == "" {
		return oops.E(oops.CodeUnauthorized, errors.New("missing WorkOS signature"), "missing WorkOS-Signature header")
	}

	if h.webhooksClient == nil {
		return oops.E(oops.CodeUnauthorized, errors.New("webhooks not configured"), "webhook processing not available")
	}

	// workos-go v6 slices the header parts without checking their length and
	// panics on short input, so reject anything that is not shaped like a
	// WorkOS signature before reading the body or handing it over. Malformed
	// headers get the same response as a bad signature.
	if !wellFormedWorkOSSignature(*payload.WorkosSignature) {
		return oops.E(oops.CodeUnauthorized, errors.New("malformed WorkOS signature header"), "invalid WorkOS webhook signature")
	}

	bodyBytes, err := io.ReadAll(body)
	if err != nil {
		return oops.E(oops.CodeBadRequest, err, "failed to read request body").LogError(ctx, h.logger)
	}

	if _, err := h.webhooksClient.ValidatePayload(*payload.WorkosSignature, string(bodyBytes)); err != nil {
		return oops.E(oops.CodeUnauthorized, err, "invalid WorkOS webhook signature")
	}

	var event webhookEvent
	if err := json.Unmarshal(bodyBytes, &event); err != nil {
		return oops.E(oops.CodeBadRequest, err, "invalid webhook payload").LogError(ctx, h.logger)
	}

	logger := h.logger.With(attr.SlogWorkOSEventType(event.Event))

	return h.dispatch(ctx, logger, event)
}

// dispatch routes a verified webhook to the per-domain Temporal workflow that
// owns the relevant cursor. Webhooks only nudge sync; each workflow's activity
// fetches authoritative pages from the Events API using its own cursor.
func (h *WebhookHandler) dispatch(ctx context.Context, logger *slog.Logger, event webhookEvent) error {
	switch event.Event {
	case string(workos.EventKindOrganizationCreated),
		string(workos.EventKindOrganizationUpdated),
		string(workos.EventKindOrganizationDeleted),
		string(workos.EventKindOrganizationDomainVerified),
		string(workos.EventKindOrganizationDomainDeleted),
		string(workos.EventKindOrganizationRoleCreated),
		string(workos.EventKindOrganizationRoleUpdated),
		string(workos.EventKindOrganizationRoleDeleted),
		string(workos.EventKindOrganizationMembershipCreated),
		string(workos.EventKindOrganizationMembershipUpdated),
		string(workos.EventKindOrganizationMembershipDeleted),
		string(workos.EventKindConnectionActivated),
		string(workos.EventKindConnectionDeactivated),
		string(workos.EventKindConnectionDeleted),
		string(workos.EventKindDirectorySyncActivated),
		string(workos.EventKindDirectorySyncDeleted),
		string(workos.EventKindDirectorySyncUserCreated),
		string(workos.EventKindDirectorySyncUserUpdated),
		string(workos.EventKindDirectorySyncUserDeleted),
		string(workos.EventKindDirectorySyncGroupCreated),
		string(workos.EventKindDirectorySyncGroupUpdated),
		string(workos.EventKindDirectorySyncGroupDeleted),
		string(workos.EventKindDirectorySyncGroupUserAdded),
		string(workos.EventKindDirectorySyncGroupUserRemoved):

		orgID := parseOrganizationID(event)
		if _, err := background.ExecuteProcessWorkOSOrganizationEventsWorkflowDebounced(ctx, h.temporalEnv, background.ProcessWorkOSEventsParams{
			WorkOSOrganizationID: orgID,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to enqueue WorkOS organization sync").LogError(ctx, logger)
		}
		return nil

	case string(workos.EventKindRoleCreated),
		string(workos.EventKindRoleUpdated),
		string(workos.EventKindRoleDeleted):
		if _, err := background.ExecuteProcessWorkOSGlobalRoleEventsWorkflowDebounced(ctx, h.temporalEnv); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to enqueue WorkOS global role sync").LogError(ctx, logger)
		}
		return nil

	case string(workos.EventKindUserCreated),
		string(workos.EventKindUserUpdated),
		string(workos.EventKindUserDeleted):
		if _, err := background.ExecuteProcessWorkOSUserEventsWorkflowDebounced(ctx, h.temporalEnv, background.ProcessWorkOSUserEventsWorkflowParams{
			WorkOSUserID: event.Data.ID,
		}); err != nil {
			return oops.E(oops.CodeUnexpected, err, "failed to enqueue WorkOS user sync").LogError(ctx, logger)
		}
		return nil

	default:
		// Unknown event types are accepted so WorkOS stops retrying them.
		return nil
	}
}

// parseOrganizationID returns the WorkOS organization ID associated
// with the event, or "" if the event does not carry one (e.g. role.* and
// user.* are environment-scoped).
//
// `organization.*` events carry the org id on `data.id`; everything else org-
// scoped carries it on `data.organization_id`.
func parseOrganizationID(event webhookEvent) string {
	if strings.HasPrefix(event.Event, "organization.") {
		return event.Data.ID
	}
	if event.Data.OrganizationID != "" {
		return event.Data.OrganizationID
	}
	if event.Data.Group.OrganizationID != "" {
		return event.Data.Group.OrganizationID
	}
	if event.Data.OrganizationDomain.OrganizationID != "" {
		return event.Data.OrganizationDomain.OrganizationID
	}
	return event.Data.User.OrganizationID
}

// wellFormedWorkOSSignature reports whether header has the shape WorkOS sends,
// "t=<unix millis>, v1=<hex HMAC>". It only checks the format; the signature
// itself is verified by the webhooks client.
func wellFormedWorkOSSignature(header string) bool {
	timestampPart, signaturePart, ok := strings.Cut(header, ",")
	if !ok || strings.Contains(signaturePart, ",") {
		return false
	}

	timestamp, ok := strings.CutPrefix(strings.TrimSpace(timestampPart), "t=")
	if !ok || timestamp == "" || strings.TrimLeft(timestamp, "0123456789") != "" {
		return false
	}

	signature, ok := strings.CutPrefix(strings.TrimSpace(signaturePart), "v1=")
	if !ok || signature == "" || strings.TrimLeft(signature, "0123456789abcdefABCDEF") != "" {
		return false
	}

	return true
}
