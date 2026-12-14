package platformmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/chat/chattitle"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	"github.com/speakeasy-api/gram/server/internal/chatredact"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	platformrepo "github.com/speakeasy-api/gram/server/internal/platformmcp/repo"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	chatSearchSortNewestFirst = "newest_first"
	chatSearchSortOldestFirst = "oldest_first"
)

const (
	// chatSearchMaxInterval bounds the from/to window a single search may scan.
	chatSearchMaxInterval = 31 * 24 * time.Hour
	// chatSearchTimeout bounds each search or read, since message text has no
	// search index and a broad window over a busy project can be slow.
	chatSearchTimeout = 10 * time.Second
	// chatSearchScanBudget bounds the messages one search call scans in a
	// project that keeps encrypted transcripts, where text is matched in Go
	// after opening each message: five chunks, well inside chatSearchTimeout.
	chatSearchScanBudget = 5 * transcriptstore.SearchChunkMessages
	// chatSearchDefaultLimit and chatSearchMaxLimit bound hits per page.
	chatSearchDefaultLimit = 10
	chatSearchMaxLimit     = 20
	// chatSearchMaxChatIDs bounds the chat_ids filter.
	chatSearchMaxChatIDs = 50
	// chatSearchSnippetRunes is the search snippet length around the match.
	chatSearchSnippetRunes = 1200
	// chatReadDefaultContext and chatReadMaxContext bound messages on each
	// side of the read anchor.
	chatReadDefaultContext = 3
	chatReadMaxContext     = 5
	// chatReadTextRunes caps each message's text in a read.
	chatReadTextRunes = 4000
)

var (
	errChatSearchInvalid = errors.New("invalid chat search request")
	errChatSearchTimeout = errors.New("chat search timed out")
)

// ChatSearchService searches and reads captured chat messages. A member reaches
// their own sessions and their owned agents' sessions; an explicit transcript
// grant widens that to the project. Organization administration never does.
type ChatSearchService struct {
	db *pgxpool.Pool
	// transcripts reads message bodies, opening encrypted transcripts for the
	// projects that keep them. Nil reads plaintext.
	transcripts *transcriptstore.Transcripts
	engine      *authz.Engine
	audit       *audit.Logger
	budget      OperationBudget
	references  *subjectReferenceCodec
	redactor    *chatredact.Redactor
	// scanBudget bounds the messages one search scans in a project that keeps
	// encrypted transcripts.
	scanBudget int
	// demoRule hides other visitors' identities in the demo organization.
	demoRule demoRuleLoader
}

// NewChatSearchService composes the external-only transcript tools. Missing
// dependencies leave stable unavailable tools registered on the server.
func NewChatSearchService(db *pgxpool.Pool, engine *authz.Engine, auditLogger *audit.Logger, budget OperationBudget, keyMaterial string) *ChatSearchService {
	codec, err := newSubjectReferenceCodec(keyMaterial)
	if db == nil || engine == nil || auditLogger == nil || !budget.valid() || err != nil {
		return nil
	}
	return &ChatSearchService{db: db, transcripts: nil, engine: engine, audit: auditLogger, budget: budget, references: codec, redactor: chatredact.New(), scanBudget: chatSearchScanBudget, demoRule: postgresDemoRule(db)}
}

// WithTranscripts makes chat search and read open message bodies through
// transcripts. Nil-safe.
func (s *ChatSearchService) WithTranscripts(transcripts *transcriptstore.Transcripts) *ChatSearchService {
	if s == nil {
		return nil
	}
	s.transcripts = transcripts
	return s
}

func (s *ChatSearchService) valid() bool {
	return s != nil && s.db != nil && s.engine != nil && s.audit != nil && s.budget.valid() && s.references != nil && s.redactor != nil
}

// SearchChatsInput selects an explicit project and date interval.
type SearchChatsInput struct {
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`

	ProjectSlug string `json:"project_slug"`

	From string `json:"from"`

	To string `json:"to"`

	// Query is a literal case-insensitive substring; empty browses messages.
	Query string `json:"query,omitempty"`

	SortOrder string `json:"sort_order,omitempty"`

	OwnerUserID string `json:"owner_user_id,omitempty"`

	// ParticipantID matches a message's user ID or a recorded participant's
	// user ID or provider user ID.
	ParticipantID string `json:"participant_id,omitempty"`

	// ParticipantProvider restricts ParticipantID to recorded participants of
	// this provider.
	ParticipantProvider string `json:"participant_provider,omitempty"`

	ChatIDs []string `json:"chat_ids,omitempty"`

	Source string `json:"source,omitempty"`

	Limit int `json:"limit,omitempty"`

	Cursor string `json:"cursor,omitempty"`
}

// ChatMessageHit is one matching captured message.
type ChatMessageHit struct {
	ChatID string `json:"chat_id"`

	ChatTitle string `json:"chat_title"`

	OwnerUserID string `json:"owner_user_id,omitempty"`

	MessageID string `json:"message_id"`

	Sequence int64 `json:"sequence"`

	CreatedAt time.Time `json:"created_at"`

	Role string `json:"role"`

	Source string `json:"source,omitempty"`

	// UserID is the message's recorded internal user, when captured.
	UserID string `json:"user_id,omitempty"`

	// Generation distinguishes stored versions of a compacted or edited
	// conversation.
	Generation int32 `json:"generation"`

	// Text is a redacted snippet around the match.
	Text string `json:"text"`

	// Truncated reports a shortened snippet or a field too large to return.
	Truncated bool `json:"truncated"`
}

// SearchChatsOutput is one page of hits.
type SearchChatsOutput struct {
	Hits []ChatMessageHit `json:"hits"`

	// NextCursor continues the search; a page may be short or empty and still
	// have one.
	NextCursor string `json:"next_cursor,omitempty"`

	// ScanIncomplete reports that this call spent its scan budget before
	// reaching the end of the date range, which only happens in projects that
	// keep encrypted transcripts. More matches may remain behind NextCursor.
	ScanIncomplete bool `json:"scan_incomplete,omitempty"`

	// Note explains ScanIncomplete and the choice it leaves to the caller.
	Note string `json:"note,omitempty"`
}

// chatSearchCursor is the keyset position of the last row a page consumed.
type chatSearchCursor struct {
	CreatedAt time.Time `json:"created_at"`

	ID uuid.UUID `json:"id"`
}

// chatSearchScope binds a cursor to the normalized filters that produced it.
type chatSearchScope struct {
	ProjectID           string   `json:"project_id"`
	From                string   `json:"from"`
	To                  string   `json:"to"`
	Query               string   `json:"query"`
	SortOrder           string   `json:"sort_order"`
	OwnerUserID         string   `json:"owner_user_id"`
	ParticipantID       string   `json:"participant_id"`
	ParticipantProvider string   `json:"participant_provider"`
	ChatIDs             []string `json:"chat_ids"`
	Source              string   `json:"source"`
	// Visibility is the member whose own scope the page was read under, or
	// empty for a project-wide page, so a cursor cannot cross between the two.
	Visibility string `json:"visibility"`
}

// chatAccess is what a caller may search and read in one project: every
// session with an unrestricted chat:read grant, otherwise their own sessions
// and the agent-only sessions of agents they own, as the dashboard decides it.
type chatAccess struct {
	project       ResolvedProject
	ownUserID     string
	ownedAgentIDs []uuid.UUID
}

func (a chatAccess) projectWide() bool {
	return a.ownUserID == ""
}

// covers reports whether a chat is readable in the member's own scope: their
// own session, or an agent-only session of an agent they own. AgentOnly is
// decided in SQL: a demoted mixed session has an empty user id, not a NULL one.
func (a chatAccess) covers(chat platformrepo.GetPlatformChatSearchChatRow) bool {
	if a.projectWide() || chat.OwnerUserID == a.ownUserID {
		return true
	}
	return chat.AgentOnly && slices.Contains(a.ownedAgentIDs, chat.AgentID.UUID)
}

func (s *ChatSearchService) authorize(ctx context.Context, principal Principal, projectID, projectSlug string) (chatAccess, error) {
	var zero chatAccess
	if !s.valid() {
		return zero, ErrUnavailable
	}
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if principal.surface() != SurfacePlatformMCP || principal.UserID == "" || principal.OrganizationID == "" || !ok || authCtx == nil || authCtx.UserID != principal.UserID || authCtx.ActiveOrganizationID != principal.OrganizationID || authCtx.SupportOrganizationID != "" || authCtx.APIKeyID != "" {
		return zero, ErrForbidden
	}
	if projectID == "" && projectSlug == "" {
		return zero, errChatSearchInvalid
	}
	readable, err := s.engine.CanReadContent(ctx)
	if err != nil || !readable {
		return zero, ErrUnavailable
	}
	if _, ok := authz.GrantsFromContext(ctx); !ok {
		return zero, ErrUnavailable
	}
	if err := s.budget.Allow(ctx, principal); err != nil {
		return zero, err
	}
	project, err := (postgresRiskProjectResolver{queries: platformrepo.New(s.db)}).Resolve(ctx, principal.OrganizationID, projectID, projectSlug)
	if err != nil {
		return zero, err
	}
	// Project-wide transcript access still takes the unrestricted grant. It is
	// evaluated rather than required: a member without it is the expected case
	// and falls back to their own scope, not a denial worth recording.
	decision, err := s.engine.Decide(authz.WithoutChallenges(ctx), authz.OrgChats(authz.OrgIDFrom(principal.OrganizationID)).Read(), authz.Chats(authz.ProjectIDOf(project.ID)).Read())
	if err != nil {
		return zero, fmt.Errorf("evaluate chat transcript access: %w", err)
	}
	if decision.AllAllowed {
		return chatAccess{project: project, ownUserID: "", ownedAgentIDs: nil}, nil
	}
	owned, err := chatrepo.New(s.db).ListOwnedAgentIDs(ctx, chatrepo.ListOwnedAgentIDsParams{
		OrganizationID: principal.OrganizationID,
		OwnerUserID:    principal.UserID,
	})
	if err != nil {
		return zero, fmt.Errorf("resolve owned agents for chat search: %w", err)
	}
	return chatAccess{project: project, ownUserID: principal.UserID, ownedAgentIDs: owned}, nil
}

// Search returns one keyset page of matching messages. The store matches raw
// stored text, in SQL or, for a project that keeps encrypted transcripts, in Go
// over a bounded scan; a hit whose redacted text no longer shows the query is
// dropped, but the page still advances past it so hidden matches never stall
// a cursor.
func (s *ChatSearchService) Search(ctx context.Context, principal Principal, input SearchChatsInput) (SearchChatsOutput, error) {
	var zero SearchChatsOutput
	if input.SortOrder == "" {
		input.SortOrder = chatSearchSortNewestFirst
	}
	limit := input.Limit
	if limit == 0 {
		limit = chatSearchDefaultLimit
	}
	from, fromErr := time.Parse(time.RFC3339Nano, input.From)
	to, toErr := time.Parse(time.RFC3339Nano, input.To)
	if fromErr != nil || toErr != nil || !to.After(from) || to.Sub(from) > chatSearchMaxInterval ||
		(input.SortOrder != chatSearchSortNewestFirst && input.SortOrder != chatSearchSortOldestFirst) ||
		!validChatSearchFilter(input.Query, 256) || !validChatSearchFilter(input.OwnerUserID, 128) || !validChatSearchFilter(input.Source, 128) ||
		!validChatSearchFilter(input.ParticipantID, 128) || !validChatSearchFilter(input.ParticipantProvider, 128) ||
		(input.ParticipantProvider != "" && input.ParticipantID == "") ||
		limit < 1 || limit > chatSearchMaxLimit || len(input.ChatIDs) > chatSearchMaxChatIDs || len(input.Cursor) > 4096 {
		return zero, errChatSearchInvalid
	}
	chatIDs := make([]uuid.UUID, 0, len(input.ChatIDs))
	for _, value := range input.ChatIDs {
		id, err := uuid.Parse(value)
		if err != nil {
			return zero, errChatSearchInvalid
		}
		chatIDs = append(chatIDs, id)
	}
	slices.SortFunc(chatIDs, func(a, b uuid.UUID) int { return strings.Compare(a.String(), b.String()) })
	chatIDs = slices.Compact(chatIDs)

	access, err := s.authorize(ctx, principal, input.ProjectID, input.ProjectSlug)
	if err != nil {
		return zero, err
	}
	project := access.project
	demoRule, err := loadDemoRule(ctx, s.demoRule, principal)
	if err != nil {
		return zero, err
	}
	// In the demo organization a filter naming someone other than the caller
	// or a member matches nothing, as a filter naming an unknown user does.
	if demoRule.HidesAny(input.OwnerUserID, input.ParticipantID) {
		return SearchChatsOutput{Hits: []ChatMessageHit{}, NextCursor: "", ScanIncomplete: false, Note: ""}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, chatSearchTimeout)
	defer cancel()

	scopeIDs := make([]string, len(chatIDs))
	for i, id := range chatIDs {
		scopeIDs[i] = id.String()
	}
	encodedScope, err := json.Marshal(chatSearchScope{
		ProjectID: project.ID.String(), From: from.UTC().Format(time.RFC3339Nano), To: to.UTC().Format(time.RFC3339Nano),
		Query: input.Query, SortOrder: input.SortOrder, OwnerUserID: input.OwnerUserID, ParticipantID: input.ParticipantID,
		ParticipantProvider: input.ParticipantProvider, ChatIDs: scopeIDs, Source: input.Source, Visibility: access.ownUserID,
	})
	if err != nil {
		return zero, fmt.Errorf("encode chat search scope: %w", err)
	}
	scope := queryScope("chat-search-v3", principal.UserID, principal.ConnectionID, string(encodedScope))
	now := time.Now()
	cursor := chatSearchCursor{CreatedAt: time.Time{}, ID: uuid.Nil}
	if input.Cursor != "" {
		value, err := s.references.DecodeScoped(input.Cursor, principal, subjectKindCursor, scope, now)
		if err != nil {
			return zero, err
		}
		if err := json.Unmarshal([]byte(value), &cursor); err != nil {
			return zero, ErrSubjectReferenceNotFound
		}
	}

	// In a project that keeps encrypted transcripts, message text is matched in
	// Go one chunk at a time, so a call scans at most chatSearchScanBudget
	// messages and may return a short page with a cursor to continue.
	page, err := s.transcripts.SearchPlatformChats(ctx, s.db, transcriptstore.PlatformChatSearchParams{
		Params: transcriptstore.SearchPlatformChatMessagesParams{
			OpenTranscripts: false,
			ProjectID:       project.ID, OrganizationID: principal.OrganizationID,
			FromTime: conv.ToPGTimestamptz(from), ToTime: conv.ToPGTimestamptz(to),
			// The own scope is ANDed with every caller filter, so owner_user_id,
			// participant_id and chat_ids can only narrow what the member may see.
			OwnUserID: access.ownUserID, OwnedAgentIds: access.ownedAgentIDs,
			ChatIds: chatIDs, OwnerUserID: input.OwnerUserID, Source: input.Source, Pattern: likeContainsPattern(input.Query),
			ParticipantID: input.ParticipantID, ParticipantProvider: input.ParticipantProvider,
			HasCursor: input.Cursor != "", OldestFirst: input.SortOrder == chatSearchSortOldestFirst,
			CursorAt: conv.ToPGTimestamptz(cursor.CreatedAt), CursorID: cursor.ID,
			RowLimit: 0,
		},
		Limit:      limit,
		ScanBudget: s.scanBudget,
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return zero, errChatSearchTimeout
		}
		return zero, fmt.Errorf("search chat messages: %w", err)
	}

	output := SearchChatsOutput{Hits: []ChatMessageHit{}, NextCursor: "", ScanIncomplete: false, Note: ""}
	owners := map[uuid.UUID]string{}
	for _, row := range page.Rows {
		text, changed, err := s.messageText(ctx, row.Content, row.ToolCalls, row.ContentRaw)
		if err != nil {
			return zero, err
		}
		title, titleChanged, err := s.redactText(ctx, chattitle.Display(row.ChatTitle, row.ChatTitleManuallySet))
		if err != nil {
			return zero, err
		}
		if input.Query != "" && (changed || titleChanged) && !containsFold(text, input.Query) && !containsFold(title, input.Query) {
			continue
		}
		source, _, err := s.redactText(ctx, row.Source)
		if err != nil {
			return zero, err
		}
		snippet, truncated := chatSnippet(text, input.Query, chatSearchSnippetRunes)
		output.Hits = append(output.Hits, ChatMessageHit{
			ChatID: row.ChatID.String(), ChatTitle: title, OwnerUserID: demoVisibleUserID(demoRule, row.OwnerUserID), MessageID: row.ID.String(),
			Sequence: row.Seq, CreatedAt: row.CreatedAt.Time.UTC(), Role: row.Role, Source: source, UserID: demoVisibleUserID(demoRule, row.UserID),
			Generation: row.Generation, Text: snippet, Truncated: truncated || row.Oversized,
		})
		owners[row.ChatID] = row.OwnerUserID
	}
	if page.More {
		value, err := json.Marshal(chatSearchCursor{CreatedAt: page.NextCreatedAt.Time.UTC(), ID: page.NextID})
		if err != nil {
			return zero, fmt.Errorf("encode chat search cursor: %w", err)
		}
		output.NextCursor, err = s.references.EncodeScoped(principal, subjectKindCursor, scope, string(value), now)
		if err != nil {
			return zero, fmt.Errorf("seal chat search cursor: %w", err)
		}
	}
	if page.ScanIncomplete {
		output.ScanIncomplete = true
		output.Note = fmt.Sprintf("This project keeps encrypted transcripts, so each call scans at most %d messages and this one stopped before reaching the end of the date range. Hits may be few or none, yet more matching messages can remain. To keep searching, call search_chats again with next_cursor and the same filters; each further call is as slow. Narrowing the date range or adding owner_user_id, participant_id, source or chat_ids makes each call cover more of what matters.", page.Scanned)
	}
	for id, owner := range owners {
		if err := s.recordAccess(ctx, principal, project.ID, id, owner); err != nil {
			return zero, err
		}
	}
	return output, nil
}

func validChatSearchFilter(value string, maxRunes int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= maxRunes && !strings.ContainsRune(value, 0)
}

// likeContainsPattern escapes LIKE wildcards so the query matches literally.
func likeContainsPattern(query string) string {
	if query == "" {
		return ""
	}
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(query) + "%"
}

func containsFold(text, query string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(query))
}

// ReadChatInput anchors a small context window on one captured message.
type ReadChatInput struct {
	// ProjectID replaces ProjectSlug before the handler runs: the ID of the project it names.
	ProjectID string `json:"-"`

	ProjectSlug string `json:"project_slug"`

	ChatID string `json:"chat_id"`

	// MessageID anchors the window; empty anchors on the latest message.
	MessageID string `json:"message_id,omitempty"`

	ContextSize *int `json:"context_size,omitempty"`
}

// ChatParticipant is a participant snapshot recorded on a message.
type ChatParticipant struct {
	Provider string `json:"provider"`

	ProviderUserID string `json:"provider_user_id"`

	UserID string `json:"user_id,omitempty"`

	DisplayName string `json:"display_name,omitempty"`
}

// ChatMessage is one captured message in a read window.
type ChatMessage struct {
	MessageID string `json:"message_id"`

	Sequence int64 `json:"sequence"`

	CreatedAt time.Time `json:"created_at"`

	Role string `json:"role"`

	Source string `json:"source,omitempty"`

	UserID string `json:"user_id,omitempty"`

	// Participants holds at most five recorded participant snapshots.
	Participants []ChatParticipant `json:"participants"`

	Generation int32 `json:"generation"`

	// Text is the redacted message, including tool calls and stored payload.
	Text string `json:"text"`

	// Truncated reports shortened text or a field too large to return.
	Truncated bool `json:"truncated"`
}

// ReadChatOutput carries capture-sequence messages around the anchor.
type ReadChatOutput struct {
	ChatID string `json:"chat_id"`

	ChatTitle string `json:"chat_title"`

	OwnerUserID string `json:"owner_user_id,omitempty"`

	Messages []ChatMessage `json:"messages"`
}

// Read checks the project and chat again; search results never grant access.
func (s *ChatSearchService) Read(ctx context.Context, principal Principal, input ReadChatInput) (ReadChatOutput, error) {
	var zero ReadChatOutput
	chatID, err := uuid.Parse(input.ChatID)
	if err != nil {
		return zero, errChatSearchInvalid
	}
	var messageID uuid.NullUUID
	if input.MessageID != "" {
		id, err := uuid.Parse(input.MessageID)
		if err != nil {
			return zero, errChatSearchInvalid
		}
		messageID = uuid.NullUUID{UUID: id, Valid: true}
	}
	size := chatReadDefaultContext
	if input.ContextSize != nil {
		size = *input.ContextSize
	}
	if size < 0 || size > chatReadMaxContext {
		return zero, errChatSearchInvalid
	}
	access, err := s.authorize(ctx, principal, input.ProjectID, input.ProjectSlug)
	if err != nil {
		return zero, err
	}
	project := access.project
	demoRule, err := loadDemoRule(ctx, s.demoRule, principal)
	if err != nil {
		return zero, err
	}
	ctx, cancel := context.WithTimeout(ctx, chatSearchTimeout)
	defer cancel()
	queries := platformrepo.New(s.db)
	chat, err := queries.GetPlatformChatSearchChat(ctx, platformrepo.GetPlatformChatSearchChatParams{OrganizationID: principal.OrganizationID, ChatID: chatID, ProjectID: project.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, ErrRiskReadNotFound
	}
	if err != nil {
		return zero, fmt.Errorf("get searched chat: %w", err)
	}
	// Someone else's session needs the transcript grant, as the dashboard's
	// per-chat gate decides it. Chat IDs are unguessable, so naming the missing
	// scope here reveals nothing a member could not already see in a listing.
	if !access.covers(chat) {
		return zero, &ExternalAuthorizationError{RequiredScope: string(authz.ScopeChatRead), RequestAccessURL: "", cause: ErrForbidden}
	}
	if err := s.recordAccess(ctx, principal, project.ID, chatID, chat.OwnerUserID); err != nil {
		return zero, err
	}
	rows, err := s.transcripts.ListPlatformChatMessages(ctx, s.db, transcriptstore.ListPlatformChatMessagesParams{OpenTranscripts: false, ProjectID: project.ID, OrganizationID: principal.OrganizationID, MessageID: messageID, ChatID: chatID, ContextSize: int32(size), FollowingLimit: int32(size + 1)})
	if err != nil {
		return zero, fmt.Errorf("read chat messages: %w", err)
	}
	if len(rows) == 0 {
		return zero, ErrRiskReadNotFound
	}
	title, _, err := s.redactText(ctx, chattitle.Display(chat.Title, chat.TitleManuallySet))
	if err != nil {
		return zero, err
	}
	output := ReadChatOutput{ChatID: chatID.String(), ChatTitle: title, OwnerUserID: demoVisibleUserID(demoRule, chat.OwnerUserID), Messages: make([]ChatMessage, 0, len(rows))}
	for _, row := range rows {
		text, _, err := s.messageText(ctx, row.Content, row.ToolCalls, row.ContentRaw)
		if err != nil {
			return zero, err
		}
		text, truncated := chatSnippet(text, "", chatReadTextRunes)
		source, _, err := s.redactText(ctx, row.Source)
		if err != nil {
			return zero, err
		}
		participantJSON, _, err := s.redactText(ctx, string(row.Participants))
		if err != nil {
			return zero, err
		}
		participants := []ChatParticipant{}
		if err := json.Unmarshal([]byte(participantJSON), &participants); err != nil {
			return zero, fmt.Errorf("decode chat participants: %w", err)
		}
		// A participant with no linked user has no established owner, so in
		// the demo organization only participants linked to a visible user
		// keep their identity.
		for i := range participants {
			if demoRule.Active() && (participants[i].UserID == "" || demoRule.Hides(participants[i].UserID)) {
				participants[i] = ChatParticipant{Provider: participants[i].Provider, ProviderUserID: "", UserID: "", DisplayName: ""}
			}
		}
		output.Messages = append(output.Messages, ChatMessage{
			MessageID: row.ID.String(), Sequence: row.Seq, CreatedAt: row.CreatedAt.Time.UTC(), Role: row.Role, Source: source,
			UserID: demoVisibleUserID(demoRule, row.UserID), Participants: participants, Generation: row.Generation, Text: text, Truncated: truncated || row.Oversized,
		})
	}
	return output, nil
}

func (s *ChatSearchService) recordAccess(ctx context.Context, principal Principal, projectID, chatID uuid.UUID, owner string) error {
	if err := s.audit.LogChatSessionAccess(ctx, s.db, audit.LogChatSessionAccessEvent{
		OrganizationID: principal.OrganizationID, ProjectID: projectID, Actor: urn.NewPrincipal(urn.PrincipalTypeUser, principal.UserID), ChatSessionURN: urn.NewChatSession(chatID), OwnerUserID: owner, ActorDisplayName: nil, ActorSlug: nil, ChatTitle: "",
	}); err != nil {
		return fmt.Errorf("audit chat search access: %w", err)
	}
	return nil
}

// chatSnippet cuts already-redacted text to maxRunes, centred near the first
// match, so truncation can never split a secret before it is masked.
func chatSnippet(text, query string, maxRunes int) (string, bool) {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text, false
	}
	match := 0
	if query != "" {
		// strings.ToLower maps rune for rune, so rune offsets carry over.
		lowered := strings.ToLower(text)
		if at := strings.Index(lowered, strings.ToLower(query)); at >= 0 {
			match = utf8.RuneCountInString(lowered[:at])
		}
	}
	start := min(max(0, match-maxRunes/3), len(runes)-maxRunes)
	return string(runes[start : start+maxRunes]), true
}
