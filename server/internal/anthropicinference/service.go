package anthropicinference

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/contentmac"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/message"
	"github.com/speakeasy-api/gram/server/internal/metering"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	"github.com/speakeasy-api/gram/server/internal/risk"
	"github.com/speakeasy-api/gram/server/internal/risk/policyflags"
	usersrepo "github.com/speakeasy-api/gram/server/internal/users/repo"
)

const (
	// verdictBudget fits the exchange within Anthropic's default 5-second timeout.
	verdictBudget = 4250 * time.Millisecond
	// scanConcurrency bounds how many inputs of one transcript are evaluated
	// at once.
	scanConcurrency = 4
	// responseBudget reserves time to serialize the verdict.
	responseBudget = 250 * time.Millisecond
	// requestBudget leaves 500ms of Anthropic's default 5-second timeout for the network.
	requestBudget = verdictBudget + responseBudget
	// titleScheduleTimeout bounds the goroutine that asks for a title, so a
	// degraded Temporal frontend cannot pin one goroutine per inference request.
	titleScheduleTimeout = 2 * time.Second
	// unavailableDenyReason is the fail-closed copy for a request that could
	// not be evaluated in full.
	unavailableDenyReason = "Speakeasy could not evaluate this request. Please try again."
	// organizationDisabledDenyReason is the deny copy while the integration's
	// organization is disabled. Retrying cannot help, so it names support.
	organizationDisabledDenyReason = "This organization is disabled. Please reach out to support@speakeasy.com for more information."
)

var errPolicyDenied = errors.New("inference policy denied")

// inputScan is what one policy input's evaluation produced. An input the
// budget or an earlier denial cut off stays unevaluated.
type inputScan struct {
	evaluated bool
	result    *risk.ScanResult
}

// The protocol has no acknowledgement flow; warn policies deny the call.
func denies(result *risk.ScanResult) bool {
	return result != nil && (result.Action == "block" || result.Action == "warn" || result.Action == "quarantine")
}

func allowVerdict() Verdict {
	return Verdict{Action: "allow", DenyReason: "", ReferenceID: ""}
}

func denyVerdict(reason string) Verdict {
	return Verdict{Action: "deny", DenyReason: reason, ReferenceID: ""}
}

type scanner interface {
	ScanForInferenceEnforcement(context.Context, risk.RealtimeScanRequest) (*risk.InferenceScanOutcome, error)
}

// ChatTitleGenerator schedules async chat title generation.
type ChatTitleGenerator interface {
	ScheduleChatTitleGeneration(ctx context.Context, chatID, orgID, projectID string) error
}

type transcriptStore interface {
	// ResolveConversation maps the frame onto the stored chat that continues
	// it and reports how (a conversationOutcome* constant). Process calls it
	// once per request and carries the result on the frame for the other
	// methods.
	ResolveConversation(context.Context, Config, Frame) (uuid.UUID, string, error)
	ResolveActor(context.Context, Config, Frame) (string, error)
	// Save archives the frame's conversation messages that are not yet stored.
	Save(context.Context, Config, Frame, string) error
}

// Service archives transcripts and runs the existing risk-policy scanner.
type Service struct {
	logger  *slog.Logger
	store   transcriptStore
	scanner scanner
	metrics *metrics
}

// NewService uses the shared chat writer so captured messages receive the same
// storage, metering, and asynchronous analysis as other imported conversations.
// A nil titles leaves archived conversations with their placeholder title.
// keys derives the per-organization keys that message identities are hashed
// under. Without a configured keyring, messages are stored by position and
// redeliveries are matched by message count.
func NewService(logger *slog.Logger, meterProvider metric.MeterProvider, db *pgxpool.Pool, writer *chat.ChatMessageWriter, scanner scanner, titles ChatTitleGenerator, keys contentmac.Keyring) *Service {
	logger = logger.With(attr.SlogComponent("anthropic-inference"))
	store := &postgresStore{db: db, writer: writer, titles: titles, logger: logger, hasher: contentmac.New(keys, identityPurpose)}

	return &Service{logger: logger, store: store, scanner: scanner, metrics: newMetrics(meterProvider, logger)}
}

// Process archives the transcript and evaluates its latest exchange. Earlier
// messages were evaluated when they arrived, and every archived message also
// gets asynchronous risk analysis, so they are not scanned again.
func (s *Service) Process(ctx context.Context, config Config, frame Frame) (Verdict, error) {
	ctx = policyflags.WithRequestMemo(ctx)
	if frame.Type == frameTypeToolCall {
		return s.processToolCall(ctx, config, frame)
	}
	budget, cancel := verdictContext(ctx)
	defer cancel()
	messages := conversationMessages(frame.Messages)
	inputs, err := policyInputs(messages)
	if err != nil {
		return Verdict{}, fmt.Errorf("decode inference transcript: %w", err)
	}
	conversation, outcome, err := s.store.ResolveConversation(budget, config, frame)
	if err != nil {
		return Verdict{}, fmt.Errorf("resolve inference conversation: %w", err)
	}
	frame.conversation, frame.conversationOutcome = conversation, outcome
	// A frame with no conversation messages (Anthropic's connection probe)
	// stores nothing, so it is not a conversation to count.
	if len(messages) > 0 {
		s.metrics.RecordConversation(ctx, frame, outcome)
		s.logger.DebugContext(ctx, "resolved inference conversation",
			attr.SlogOrganizationID(config.OrganizationID), attr.SlogProjectID(config.ProjectID.String()),
			attr.SlogChatID(conversation.String()), attr.SlogInferenceConversationOutcome(outcome),
			attr.SlogInferenceApplication(inferenceSource(frame.Source.Application)),
			attr.SlogInferenceHasSessionID(frame.SessionID != ""),
			attr.SlogInferenceMessageCount(len(messages)))
	}
	userID, err := s.store.ResolveActor(budget, config, frame)
	if err != nil {
		return Verdict{}, fmt.Errorf("resolve inference hook actor: %w", err)
	}
	if err := s.store.Save(budget, config, frame, userID); err != nil {
		return Verdict{}, fmt.Errorf("store inference transcript: %w", err)
	}
	start := firstInputAt(inputs, latestExchangeStart(messages))
	scans, err := s.scanInputs(budget, config, frame, userID, inputs, start)
	if err != nil {
		return Verdict{}, err
	}
	if err := ctx.Err(); err != nil {
		return Verdict{}, fmt.Errorf("inference policy deadline: %w", err)
	}
	if match := firstDenial(scans[start:]); match != nil {
		return policyDenial(match), nil
	}
	if slices.ContainsFunc(scans[start:], func(scan inputScan) bool { return !scan.evaluated }) {
		// A failed evaluation must not silently allow inference, including when
		// Anthropic's administrator selected allow-on-webhook-failure.
		s.logger.WarnContext(ctx, "inference verdict budget exhausted",
			attr.SlogOrganizationID(config.OrganizationID), attr.SlogProjectID(config.ProjectID.String()),
			attr.SlogInferenceInputCount(len(inputs)-start))
		return denyVerdict(unavailableDenyReason), nil
	}
	return allowVerdict(), nil
}

// processToolCall judges the tool calls Claude just produced, before any of
// them runs. It stores nothing: the next prompt frame carries the same
// assistant message and archives it once.
func (s *Service) processToolCall(ctx context.Context, config Config, frame Frame) (Verdict, error) {
	budget, cancel := verdictContext(ctx)
	defer cancel()
	inputs, err := toolCallInputs(frame.Messages)
	if err != nil {
		return Verdict{}, fmt.Errorf("decode inference tool calls: %w", err)
	}
	if len(inputs) == 0 {
		return allowVerdict(), nil
	}
	userID, err := s.store.ResolveActor(budget, config, frame)
	if err != nil {
		return Verdict{}, fmt.Errorf("resolve inference hook actor: %w", err)
	}
	scans, err := s.scanInputs(budget, config, frame, userID, inputs, 0)
	if err != nil {
		return Verdict{}, err
	}
	if err := ctx.Err(); err != nil {
		return Verdict{}, fmt.Errorf("inference policy deadline: %w", err)
	}
	if match := firstDenial(scans); match != nil {
		return policyDenial(match), nil
	}
	if slices.ContainsFunc(scans, func(scan inputScan) bool { return !scan.evaluated }) {
		s.logger.WarnContext(ctx, "inference tool call verdict budget exhausted",
			attr.SlogOrganizationID(config.OrganizationID), attr.SlogProjectID(config.ProjectID.String()),
			attr.SlogInferenceInputCount(len(inputs)))
		return denyVerdict(unavailableDenyReason), nil
	}
	return allowVerdict(), nil
}

// toolCallInputs are the tool requests in a tool call frame's last message,
// the assistant message whose calls the verdict gates. Earlier messages the
// protocol may add were judged by their prompt frame, and the message's text
// has already been delivered, so neither is scanned here.
func toolCallInputs(messages []Message) ([]policyInput, error) {
	if len(messages) == 0 {
		return nil, nil
	}
	inputs, err := policyInputs(messages[len(messages)-1:])
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(inputs, func(input policyInput) bool { return input.kind != message.ToolRequest }), nil
}

func policyDenial(match *risk.ScanResult) Verdict {
	return denyVerdict(conv.Default(conv.PtrValOr(match.UserMessage, ""), "This request was blocked by your organization's security policy."))
}

// verdictContext keeps response headroom before ctx's deadline.
func verdictContext(ctx context.Context) (context.Context, context.CancelFunc) {
	duration := verdictBudget
	if deadline, ok := ctx.Deadline(); ok {
		duration = min(duration, time.Until(deadline)-responseBudget)
	}
	return context.WithTimeout(ctx, duration)
}

func firstInputAt(inputs []policyInput, message int) int {
	if index := slices.IndexFunc(inputs, func(input policyInput) bool { return input.message >= message }); index >= 0 {
		return index
	}
	return len(inputs)
}

// scanInputs evaluates inputs[start:]. A policy match stops the remaining scans.
func (s *Service) scanInputs(ctx context.Context, config Config, frame Frame, userID string, inputs []policyInput, start int) ([]inputScan, error) {
	scans := make([]inputScan, len(inputs))
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(scanConcurrency)
	for index := start; index < len(inputs) && groupCtx.Err() == nil; index++ {
		group.Go(func() error {
			// group.Go can block on a free slot past the budget, so the loop
			// check may be stale by the time this runs.
			if groupCtx.Err() != nil {
				return nil
			}
			outcome, err := s.scanner.ScanForInferenceEnforcement(groupCtx, scanRequest(config, frame, userID, index, inputs[index]))
			if err != nil {
				if groupCtx.Err() != nil {
					return nil
				}
				return fmt.Errorf("scan input %d: %w", index, err)
			}
			scan := inputScan{evaluated: true, result: nil}
			if outcome != nil {
				scan.result = outcome.Result
			}
			scans[index] = scan
			if denies(scan.result) {
				return errPolicyDenied
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil && !errors.Is(err, errPolicyDenied) {
		return nil, fmt.Errorf("evaluate inference policy: %w", err)
	}
	return scans, nil
}

func firstDenial(scans []inputScan) *risk.ScanResult {
	for _, scan := range scans {
		if denies(scan.result) {
			return scan.result
		}
	}
	return nil
}

func scanRequest(config Config, frame Frame, userID string, index int, input policyInput) risk.RealtimeScanRequest {
	return risk.RealtimeScanRequest{
		Provenance: metering.RiskProvenance{
			OrganizationID:         config.OrganizationID,
			ProjectID:              config.ProjectID,
			RiskPolicyID:           uuid.Nil,
			RiskPolicyVersion:      0,
			PolicyLinkReason:       "",
			ChatID:                 uuid.Nil,
			ExternalConversationID: frame.SessionID,
			ChatMessageID:          uuid.Nil,
			ContentPartID:          uuid.Nil,
			MessageLinkReason:      "realtime_message_not_resolved",
			OperationID:            fmt.Sprintf("anthropic-inference:%s:%d", frame.RequestID, index),
			ExecutionPath:          "realtime_local",
			RequestID:              frame.RequestID,
			MessageType:            input.kind,
			HookSource:             inferenceSource(frame.Source.Application),
			UserID:                 userID,
			ToolCallID:             input.toolCallID,
			ToolName:               input.tool,
			Model:                  "",
			Provider:               "",
		},
		Text:        input.text,
		MessageType: input.kind,
		ToolName:    input.tool,
		ToolCallID:  input.toolCallID,
	}
}

type policyInput struct {
	kind       message.Type
	tool       string
	text       string
	toolCallID string
	// message is the index, within the messages given to policyInputs, of the
	// message this input came from.
	message int
}

// Preserve each block as an independent policy input so tool arguments stay
// valid JSON and content-specific policy scope expressions retain their meaning.
func policyInputs(messages []Message) ([]policyInput, error) {
	var inputs []policyInput
	for index, msg := range messages {
		if msg.Role != "user" && msg.Role != "assistant" {
			continue
		}
		blocks, err := knownBlocks(msg.Content)
		if err != nil {
			return nil, err
		}
		for _, block := range blocks {
			input := policyInput{kind: "", tool: "", text: "", toolCallID: "", message: index}
			switch block.Type {
			case "text":
				input.kind, input.text = message.User, block.Text
				if msg.Role == "assistant" {
					input.kind = message.Assistant
				}
			case "attachment":
				input.kind, input.text = message.PromptAttachment, block.Text
			case "tool_use":
				// Inference hooks use tool_name; the standard Messages API uses name.
				// Accept either so both documented protocol shapes are handled.
				input.kind, input.tool, input.text = message.ToolRequest, conv.Default(block.ToolName, block.Name), string(block.Input)
				input.toolCallID = block.ID
			case "tool_result":
				input.kind, input.tool, input.text = message.ToolResponse, block.ToolName, block.Content
				input.toolCallID = block.ToolUseID
			}
			if input.text == "" && input.tool == "" {
				continue
			}
			inputs = append(inputs, input)
		}
	}
	return inputs, nil
}

type postgresStore struct {
	db     *pgxpool.Pool
	writer *chat.ChatMessageWriter
	titles ChatTitleGenerator
	logger *slog.Logger
	hasher contentmac.Hasher
}

// messageHasher hashes message identities under the organization's key.
func (s *postgresStore) messageHasher(config Config) messageHasher {
	return messageHasher{hasher: s.hasher, organizationID: config.OrganizationID}
}

func (s *postgresStore) ResolveActor(ctx context.Context, config Config, frame Frame) (string, error) {
	// Resolve the configured project on every request, including connection tests,
	// so deleted projects and accidentally crossed organization bindings fail closed.
	_, err := projectsrepo.New(s.db).GetProjectByIDAndOrganizationID(ctx, projectsrepo.GetProjectByIDAndOrganizationIDParams{
		ID:             config.ProjectID,
		OrganizationID: config.OrganizationID,
	})
	if err != nil {
		return "", fmt.Errorf("validate inference project: %w", err)
	}
	actor := frame.Actor
	if actor.Type == "user" && actor.EmailAddress != "" {
		users, err := usersrepo.New(s.db).GetConnectedUsersByEmails(ctx, usersrepo.GetConnectedUsersByEmailsParams{Emails: []string{conv.NormalizeEmail(actor.EmailAddress)}, OrganizationID: config.OrganizationID})
		if err != nil {
			return "", fmt.Errorf("resolve inference user: %w", err)
		}
		if len(users) == 1 {
			return users[0].ID, nil
		}
	}
	// Conversation identity includes the provider actor, so this fallback cannot
	// borrow the owner of another actor's conversation.
	chatID, err := s.conversation(ctx, config, frame)
	if err != nil {
		return "", err
	}
	conversation, err := chatrepo.New(s.db).GetChat(ctx, chatrepo.GetChatParams{ID: chatID, ProjectID: config.ProjectID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve last known inference user: %w", err)
	}
	return conversation.UserID.String, nil
}

func (s *postgresStore) Save(ctx context.Context, config Config, frame Frame, userID string) error {
	_, err := s.archive(ctx, config, frame, userID)
	return err
}

// archive stores the frame's new messages and returns the index, within
// conversationMessages(frame.Messages), of the first one it had not seen before.
func (s *postgresStore) archive(ctx context.Context, config Config, frame Frame, userID string) (int, error) {
	if len(frame.Messages) == 0 {
		return 0, nil
	}
	// The external user label is displayed in conversation views. Keep the
	// stable provider actor ID in conversationID, independently of this label.
	// Use the email when present so the conversation header matches its messages,
	// but pass null to the upsert when absent — letting COALESCE preserve a label
	// that was set by an earlier frame rather than overwriting it with the actor ID.
	externalUserIDLabel := conv.NormalizeEmail(frame.Actor.EmailAddress)
	now := time.Now().UTC()
	// Namespacing isolates these opaque, sometimes client-asserted session ids
	// from native hooks and Compliance imports. A frame without a usable
	// session is keyed by the chat already holding its transcript prefix when
	// there is one (see ResolveConversation), else by its request.
	candidateID, err := s.conversation(ctx, config, frame)
	if err != nil {
		return 0, err
	}
	externalChatID := "anthropic-inference:" + candidateID.String()
	conversation, err := chatrepo.New(s.db).UpsertExternalChat(ctx, chatrepo.UpsertExternalChatParams{
		ID:                candidateID,
		ProjectID:         config.ProjectID,
		OrganizationID:    config.OrganizationID,
		UserID:            conv.ToPGTextEmpty(userID),
		ExternalUserID:    conv.ToPGTextEmpty(externalUserIDLabel),
		ExternalChatID:    conv.ToPGText(externalChatID),
		Title:             conv.ToPGText(chat.DefaultInferenceChatTitle),
		CreatedAt:         conv.ToPGTimestamptz(now),
		UpdatedAt:         conv.ToPGTimestamptz(now),
		PreferStoredTitle: true,
	})
	if err != nil {
		return 0, fmt.Errorf("upsert inference conversation: %w", err)
	}
	chatID := conversation.ID
	// Only a chat this frame created can lack the key: an adopted chat was
	// matched on it and a chat continued by session was keyed when created.
	// The update keeps an existing key, so a redelivery is harmless.
	// Anonymous frames have no key to record.
	if key := actorKey(config, frame); key != nil && frame.conversationOutcome != conversationOutcomeAdoptedPrefix && frame.conversationOutcome != conversationOutcomeSession {
		if err := chatrepo.New(s.db).SetInferenceActorKey(ctx, chatrepo.SetInferenceActorKeyParams{
			InferenceActorKey: key, ID: chatID, ProjectID: config.ProjectID,
		}); err != nil {
			return 0, fmt.Errorf("record inference actor key: %w", err)
		}
	}
	// When this frame omits the actor email, use the label preserved on the
	// conversation (written by an earlier frame that had one) so new messages
	// stay consistent with the conversation header and existing messages.
	// Fall back to Actor.ID only when no label has been established yet.
	externalUserIDForMessages := externalUserIDLabel
	if externalUserIDForMessages == "" {
		chat, err := chatrepo.New(s.db).GetChat(ctx, chatrepo.GetChatParams{ID: chatID, ProjectID: config.ProjectID})
		if err != nil {
			return 0, fmt.Errorf("load inference conversation label: %w", err)
		}
		if chat.ExternalUserID.Valid {
			externalUserIDForMessages = chat.ExternalUserID.String
		} else {
			externalUserIDForMessages = frame.Actor.ID
		}
	}
	if err := chatrepo.New(s.db).UpdateInferenceMessageAttribution(ctx, chatrepo.UpdateInferenceMessageAttributionParams{
		ChatID: chatID, ProjectID: uuid.NullUUID{UUID: config.ProjectID, Valid: true}, ActorEmail: conv.ToPGTextEmpty(conv.NormalizeEmail(frame.Actor.EmailAddress)), UserID: conv.ToPGTextEmpty(userID), Source: inferenceSource(frame.Source.Application),
	}); err != nil {
		return 0, fmt.Errorf("refresh inference message attribution: %w", err)
	}

	messages := conversationMessages(frame.Messages)
	start, prev, err := s.alignFrame(ctx, config, chatID, messages)
	if err != nil {
		return 0, err
	}
	hasher := s.messageHasher(config)
	writes := make([]chat.ExternalMessageWrite, 0, max(0, len(messages)-start))
	parts := make(map[uuid.UUID][]chatrepo.CreateChatContentPartParams)
	for index := start; index < len(messages); index++ {
		msg := messages[index]
		// The chained identity makes concurrent deliveries and retries share the
		// same rows, while identical messages at different positions stay apart.
		// Without a keyring the position names the message instead.
		id := ordinalIdentityID(index)
		identity, err := hasher.next(prev, msg)
		switch {
		case errors.Is(err, contentmac.ErrUnavailable):
		case err != nil:
			return 0, err
		default:
			prev, id = identity.chain, messageIdentityID(identity)
		}
		rows, attachments, err := storageBlocks(msg, id)
		if err != nil {
			return 0, fmt.Errorf("decode inference storage blocks: %w", err)
		}
		for rowIndex, row := range rows {
			externalID := fmt.Sprintf("%s/block:%d", id, rowIndex)
			// Only the final row carries the counted ordinal. Partial writes can be
			// retried without counting an incompletely stored incoming message.
			if rowIndex == len(rows)-1 {
				externalID = id
			}
			messageID, err := uuid.NewV7()
			if err != nil {
				return 0, fmt.Errorf("generate inference message ID: %w", err)
			}
			createdAt := conv.ToPGTimestamptz(now.Add(time.Duration(len(writes)) * time.Microsecond))
			if rowIndex == len(rows)-1 && len(attachments) > 0 {
				contents := make([][]byte, len(attachments))
				for i, attachment := range attachments {
					contents[i] = []byte(attachment.Text)
				}
				urls, err := s.writer.WriteContentPartAssets(ctx, config.ProjectID, chatID, contents)
				if err != nil {
					return 0, fmt.Errorf("store inference attachments: %w", err)
				}
				for i, attachment := range attachments {
					metadata, err := json.Marshal(map[string]string{"display_path": attachment.FileName})
					if err != nil {
						return 0, fmt.Errorf("encode inference attachment metadata: %w", err)
					}
					parts[messageID] = append(parts[messageID], chatrepo.CreateChatContentPartParams{
						ChatID: chatID, ProjectID: config.ProjectID, Kind: message.PromptAttachment,
						ContentAssetUrl: urls[i], ExternalID: conv.ToPGText(fmt.Sprintf("%s/attachment:%d", id, i)),
						ParentChatMessageID: uuid.NullUUID{UUID: messageID, Valid: true}, Version: pgtype.Int4{Int32: 0, Valid: false},
						Source: conv.ToPGText(inferenceSource(frame.Source.Application)), Metadata: metadata,
						RiskAnalyzedAt: pgtype.Timestamptz{Time: time.Time{}, InfinityModifier: pgtype.Finite, Valid: false}, CreatedAt: createdAt,
					})
				}
			}
			writes = append(writes, chat.ExternalMessageWrite{
				Params: chatrepo.CreateExternalChatMessageParams{
					ID:                messageID,
					ChatID:            chatID,
					Role:              row.role,
					ProjectID:         config.ProjectID,
					Content:           row.content,
					ContentRaw:        msg.Content,
					ContentAssetUrl:   pgtype.Text{String: "", Valid: false},
					StorageError:      pgtype.Text{String: "", Valid: false},
					Model:             conv.ToPGTextEmpty(frame.Model),
					MessageID:         pgtype.Text{String: "", Valid: false},
					ToolCallID:        conv.ToPGTextEmpty(row.toolCallID),
					UserID:            conv.ToPGTextEmpty(userID),
					ExternalUserID:    conv.ToPGTextEmpty(externalUserIDForMessages),
					ExternalMessageID: conv.ToPGText(externalID),
					FinishReason:      pgtype.Text{String: "", Valid: false},
					ToolCalls:         row.toolCalls,
					PromptTokens:      0,
					CompletionTokens:  0,
					TotalTokens:       0,
					Origin:            conv.ToPGText("anthropic-inference"),
					UserAgent:         pgtype.Text{String: "", Valid: false},
					IpAddress:         pgtype.Text{String: "", Valid: false},
					Source:            conv.ToPGText(inferenceSource(frame.Source.Application)),
					ContentHash:       nil,
					Generation:        0,
					CreatedAt:         createdAt,
				},
				BillingUserID:     userID,
				WorkloadSource:    metering.WorkloadSourceHook,
				UserEmail:         frame.Actor.EmailAddress,
				Provider:          "anthropic",
				InferenceProvider: "anthropic",
				HookHostname:      "",
				AccountType:       "team",
				BillingMode:       "unknown",
			})
		}
	}
	if _, err := s.writer.WriteExternalWithContentParts(ctx, config.ProjectID, writes, parts); err != nil {
		return 0, fmt.Errorf("write inference messages: %w", err)
	}
	// PreferStoredTitle keeps a generated title, so scheduling stops once one
	// lands and an agent loop costs one start rather than one per model call.
	if len(writes) > 0 && chat.IsPlaceholderTitle(conversation.Title.String) {
		s.scheduleTitle(ctx, config, chatID)
	}
	return start, nil
}

// scheduleTitle asks the title generator to replace the inference placeholder.
// It runs off the request goroutine: the verdict is on a hard budget and a
// Temporal round trip must not spend any of it.
func (s *postgresStore) scheduleTitle(ctx context.Context, config Config, chatID uuid.UUID) {
	if s.titles == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), titleScheduleTimeout)
		defer cancel()
		if err := s.titles.ScheduleChatTitleGeneration(ctx, chatID.String(), config.OrganizationID, config.ProjectID.String()); err != nil {
			s.logger.WarnContext(ctx, "failed to schedule inference conversation title generation",
				attr.SlogError(err),
				attr.SlogChatID(chatID.String()),
			)
		}
	}()
}

// alignFrame locates the incoming transcript within stored history and
// returns the index of the first message not yet stored, with the chain the
// next stored message follows.
//
// A frame that cannot be aligned on content is continued by count: history
// stored by position matches nothing, and a client that rewrote every stored
// message in place is still sending the same conversation, so its history is
// not archived a second time.
//
// Only a match on a keyed identity proves which prefix the chat holds. After a
// count or an unkeyed match, the chain is rooted in the chat and its stored
// message count instead, so the next message can never pass for the end of a
// prefix the chat may not hold when a frame without a session id looks for
// its conversation.
func (s *postgresStore) alignFrame(ctx context.Context, config Config, chatID uuid.UUID, messages []Message) (int, string, error) {
	queries := chatrepo.New(s.db)
	projectID := uuid.NullUUID{UUID: config.ProjectID, Valid: true}
	hasher := s.messageHasher(config)
	rows, err := queries.ListInferenceMessageIdentities(ctx, chatrepo.ListInferenceMessageIdentitiesParams{
		ChatID: chatID, ProjectID: projectID, RowLimit: alignmentAnchors,
	})
	if err != nil {
		return 0, "", fmt.Errorf("list stored inference messages: %w", err)
	}
	if len(rows) == 0 {
		return 0, "", nil
	}
	stored := make([]storedAnchor, 0, len(rows))
	for _, row := range slices.Backward(rows) {
		stored = append(stored, storedAnchorFor(row.ExternalMessageID.String, row.ContentHash))
	}
	start, anchor, ok, err := alignTranscript(hasher, stored, messages)
	switch {
	case err != nil:
		return 0, "", err
	case ok && anchor.keyed != nil:
		return start, anchor.keyed.chain, nil
	case ok && start == len(messages):
		// Nothing is appended, so no predecessor is needed.
		return start, "", nil
	}

	// An unverified append needs the stored count, and the count must describe
	// the history it aligns on. Align again on anchors read in the same
	// statement as the count, so a delivery committed in between can't split them.
	counted, err := queries.ListInferenceMessageIdentitiesWithCount(ctx, chatrepo.ListInferenceMessageIdentitiesWithCountParams{
		ChatID: chatID, ProjectID: projectID, RowLimit: alignmentAnchors,
	})
	if err != nil {
		return 0, "", fmt.Errorf("list stored inference messages with count: %w", err)
	}
	if len(counted) == 0 {
		return 0, "", nil
	}
	stored = stored[:0]
	for _, row := range slices.Backward(counted) {
		stored = append(stored, storedAnchorFor(row.ExternalMessageID.String, row.ContentHash))
	}
	start, anchor, ok, err = alignTranscript(hasher, stored, messages)
	if err != nil {
		return 0, "", err
	}
	if ok && anchor.keyed != nil {
		return start, anchor.keyed.chain, nil
	}
	storedCount := counted[0].StoredCount
	if !ok {
		start = min(int(storedCount), len(messages))
	}
	return start, unverifiedChainRoot(chatID, storedCount), nil
}

// unverifiedChainRoot is the predecessor of the first message appended after
// an alignment that did not prove the chat's prefix. It is not a keyed hash,
// so no chain computed from a frame's messages can equal it. It names the
// stored message count, so concurrent copies appending after the same stored
// history agree on it however they aligned, and the same message appended
// after two different boundaries is stored twice.
func unverifiedChainRoot(chatID uuid.UUID, storedCount int64) string {
	return "chat:" + chatID.String() + "/count:" + strconv.FormatInt(storedCount, 10)
}

// actorIdentity is the stable provider actor id a frame asserts, preferring
// the account id over the email, and whether it has one at all.
func actorIdentity(frame Frame) (string, bool) {
	actorID := conv.Default(frame.Actor.ID, conv.NormalizeEmail(frame.Actor.EmailAddress))
	return actorID, actorID != ""
}

// Include the actor because Claude Code session ids can be client asserted.
// Neither another actor nor another project can append to this conversation.
// A frame with no actor is request-scoped.
func conversationID(config Config, frame Frame) uuid.UUID {
	actorID, hasActor := actorIdentity(frame)
	sessionID := conv.Default(frame.SessionID, frame.RequestID)
	if !hasActor {
		sessionID = frame.RequestID
	}
	identity, _ := json.Marshal([]string{config.TenantID, frame.Actor.Type, actorID, sessionID})
	return uuid.NewSHA1(config.ProjectID, identity)
}

// actorKey fingerprints the provider actor a conversation belongs to: the
// same tuple conversationID hashes, minus the session. It is stored on the
// chat so a transcript prefix match can refuse another actor's conversation.
// A frame with no actor has no key: it can neither be adopted into nor
// adopt an archived conversation.
func actorKey(config Config, frame Frame) []byte {
	actorID, hasActor := actorIdentity(frame)
	if !hasActor {
		return nil
	}
	identity, _ := json.Marshal([]string{config.TenantID, frame.Actor.Type, actorID})
	sum := sha256.Sum256(identity)
	return sum[:]
}

// conversation returns the chat the frame resolved to, resolving it when the
// caller did not go through Process.
func (s *postgresStore) conversation(ctx context.Context, config Config, frame Frame) (uuid.UUID, error) {
	if frame.conversation != uuid.Nil {
		return frame.conversation, nil
	}
	id, _, err := s.ResolveConversation(ctx, config, frame)
	return id, err
}

// ResolveConversation maps a frame onto a stored chat. A frame with a session
// id continues the chat that id names, or starts it: a sessioned product
// that forks a conversation under a new session id must not be folded into
// the original, so content matching is reserved for frames that carry no
// session id at all (the protocol allows that, and some products send none).
// For those, the identities the frame's own newest prefixes would carry are
// looked up, and the actor's chat whose newest stored message is one of them
// is adopted. A chat whose history merely starts like the frame is never
// adopted, so two conversations sharing an opening stay apart, and when two
// of the actor's chats end in the same prefix none is chosen. Anything else
// is a new chat keyed as conversationID does.
func (s *postgresStore) ResolveConversation(ctx context.Context, config Config, frame Frame) (uuid.UUID, string, error) {
	candidate := conversationID(config, frame)
	queries := chatrepo.New(s.db)
	if frame.SessionID != "" {
		exists, err := queries.InferenceChatExists(ctx, chatrepo.InferenceChatExistsParams{ID: candidate, ProjectID: config.ProjectID})
		if err != nil {
			return uuid.Nil, "", fmt.Errorf("load inference conversation: %w", err)
		}
		if exists {
			return candidate, conversationOutcomeSession, nil
		}
		return candidate, conversationOutcomeNew, nil
	}
	messages := conversationMessages(frame.Messages)
	key := actorKey(config, frame)
	if len(messages) < 2 || key == nil {
		// A single message has no stored prefix to continue, and an anonymous
		// frame has no actor to continue it as.
		return candidate, conversationOutcomeNew, nil
	}
	// Newest prefix first: a continuation normally appends a few messages,
	// and the longest stored prefix is the chat to continue. One query takes
	// every candidate identity and returns the longest match.
	prefixes, err := prefixIdentities(s.messageHasher(config), messages)
	if errors.Is(err, contentmac.ErrUnavailable) {
		// Without a keyring no message carries an identity to adopt a chat by.
		return candidate, conversationOutcomeNew, nil
	}
	if err != nil {
		return uuid.Nil, "", err
	}
	identities := make([]string, 0, alignmentAnchors)
	for k := len(messages); k >= max(1, len(messages)-alignmentAnchors+1); k-- {
		identities = append(identities, messageIdentityID(prefixes[k-1]))
	}
	rows, err := queries.FindInferenceChatsByNewestMessageIdentity(ctx, chatrepo.FindInferenceChatsByNewestMessageIdentityParams{
		ProjectID:          uuid.NullUUID{UUID: config.ProjectID, Valid: true},
		ExternalMessageIds: identities,
		InferenceActorKey:  key,
	})
	if err != nil {
		return uuid.Nil, "", fmt.Errorf("find inference conversation by transcript prefix: %w", err)
	}
	// The first identity any chat ends in is the longest stored prefix. Two
	// chats ending in it are two conversations that so far read the same
	// (the same opening prompt twice), and neither may be guessed.
	for _, identity := range identities {
		var matches []uuid.UUID
		for _, row := range rows {
			if row.ExternalMessageID.String == identity {
				matches = append(matches, row.ChatID)
			}
		}
		switch len(matches) {
		case 0:
			continue
		case 1:
			return matches[0], conversationOutcomeAdoptedPrefix, nil
		default:
			return candidate, conversationOutcomeAmbiguousPrefix, nil
		}
	}
	return candidate, conversationOutcomeNew, nil
}

// productSource maps Anthropic's application names to product surfaces and
// reports whether the name is one it knows. In this protocol claude-code
// identifies the web product, not the local CLI. Unknown names pass through
// unchanged, so storage keeps whatever the client sent.
func productSource(application string) (string, bool) {
	switch source := strings.TrimSpace(application); source {
	case "claude-ai":
		return "claude-chat-web", true
	case "claude-code":
		return "claude-code-web", true
	case "claude-design":
		return source, true
	case "":
		return "anthropic-inference", true
	default:
		return source, false
	}
}

// inferenceSource is the product surface recorded on stored messages.
func inferenceSource(application string) string {
	source, _ := productSource(application)
	return source
}
