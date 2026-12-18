package transcriptstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/batchrepo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/plainrepo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
)

// Every write of a message's protected fields, insert or update, goes through
// a protector, so the two cannot drift apart:
//
//   - prepare reads the fields once, in the text form Postgres stores for
//     jsonb, measures their metadata, and decides what the columns hold: the
//     fields, or empty ones in encrypted mode;
//   - the caller's INSERT or UPDATE writes those columns and the metadata in
//     one statement;
//   - finish seals the same fields (outside plaintext mode); finishInserted
//     does the same for new rows.

// protector applies a project's mode to the protected fields of one write.
type protector struct {
	// store is nil in plaintext mode: nothing is sealed, opened or counted.
	store          *Store
	rules          modeRules
	q              *repo.Queries
	codec          *transcriptcrypto.Codec
	organizationID string
	projectID      uuid.UUID
}

// write is one message's protected fields as a write stores them.
type write struct {
	// stored is what the chat_messages columns hold.
	stored transcriptcrypto.ProtectedFields
	// sealed is what the transcript holds.
	sealed transcriptcrypto.ProtectedFields
	// meta is measured from sealed.
	meta metadata
}

// protector reads the project's mode on db, the write's own transaction, so
// every insert and update stores the message as the mode says at that moment.
func (t *Transcripts) protector(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID) (*protector, error) {
	var store *Store
	if t != nil {
		store = t.store
	}
	if db == nil || organizationID == "" || projectID == uuid.Nil {
		return nil, ErrInvalid
	}
	mode, err := t.CurrentMode(ctx, db, projectID)
	if err != nil {
		return nil, err
	}
	// Read-only Transcripts know the project keeps transcripts but cannot
	// seal one, so a write would leave plaintext only.
	if mode != ModePlaintext && store == nil {
		return nil, fmt.Errorf("%w: this process cannot seal encrypted chat transcripts", ErrInvalid)
	}
	return store.protector(db, organizationID, projectID, mode)
}

// protector builds the codec from the cached key before anything is written,
// so a cold key fails the write first.
func (s *Store) protector(db repo.DBTX, organizationID string, projectID uuid.UUID, mode Mode) (*protector, error) {
	if db == nil || organizationID == "" || projectID == uuid.Nil {
		return nil, ErrInvalid
	}
	p := &protector{store: nil, rules: mode.rules(), q: repo.New(db), codec: nil, organizationID: organizationID, projectID: projectID}
	if !p.rules.sealsTranscript {
		return p, nil
	}
	codec, err := transcriptcrypto.NewIn(s.service, db, organizationID)
	if err != nil {
		return nil, safe(err)
	}
	p.store, p.codec = s, codec
	return p, nil
}

// prepare reads each message's protected fields in the text form Postgres
// stores, with one query for the batch.
func (p *protector) prepare(ctx context.Context, fields []transcriptcrypto.ProtectedFields) ([]write, error) {
	canonical, err := canonicalAll(ctx, p.q, fields)
	if err != nil {
		return nil, err
	}
	writes := make([]write, len(canonical))
	for i, f := range canonical {
		stored := f
		if !p.rules.writesPlaintextColumns {
			stored = emptyProtectedFields
		}
		writes[i] = write{stored: stored, sealed: f, meta: metadataOf(f.Content, f.ContentRaw, f.ToolCalls)}
	}
	return writes, nil
}

// finish seals the message's transcript, once its row holds w.stored and
// w.meta. The row is locked by that write until the transaction ends.
func (p *protector) finish(ctx context.Context, chatID, messageID uuid.UUID, w write) error {
	return p.seal(ctx, chatID, messageID, w)
}

// insertedMessage is one row a write just inserted.
type insertedMessage struct {
	chatID    uuid.UUID
	messageID uuid.UUID
	write     write
}

// finishInserted is finish for rows the same transaction just inserted.
func (p *protector) finishInserted(ctx context.Context, rows []insertedMessage) error {
	for _, r := range rows {
		if err := p.seal(ctx, r.chatID, r.messageID, r.write); err != nil {
			return err
		}
	}
	return nil
}

// seal stores the message's transcript outside plaintext mode.
func (p *protector) seal(ctx context.Context, chatID, messageID uuid.UUID, w write) error {
	if !p.rules.sealsTranscript {
		return nil
	}
	return sealTranscript(ctx, p.q, p.codec, p.organizationID, p.projectID, chatID, messageID, w.sealed)
}

// observe starts a span named name for an operation given count messages,
// and returns the observation that records it in the metrics pick chooses.
// The caller defers end with its error and reports what it wrote with wrote.
func (p *protector) observe(ctx context.Context, name string, pick func(*storeMetrics) operationMetrics, count int) (context.Context, *observation) {
	return p.store.observe(ctx, name, pick, p.organizationID, p.projectID, count)
}

// observe starts a span named name and returns the observation that records
// its duration, outcome and message count in the metrics pick chooses. A nil
// store returns a nil observation, which records nothing.
func (s *Store) observe(ctx context.Context, name string, pick func(*storeMetrics) operationMetrics, organizationID string, projectID uuid.UUID, count int) (context.Context, *observation) {
	if s == nil {
		return ctx, nil
	}
	//nolint:spancheck // the caller defers observation.end, which ends the span.
	ctx, span := s.tracer.Start(ctx, name, trace.WithAttributes(
		attr.ProjectID(projectID.String()),
		attr.OrganizationID(organizationID),
		attr.TranscriptShadowMessageCount(count),
	))
	//nolint:spancheck // the caller defers observation.end, which ends the span.
	return ctx, &observation{span: span, metrics: pick(s.metrics), projectID: projectID, count: count, written: 0, start: time.Now()}
}

// observation is one traced and measured store operation. A nil observation
// does nothing.
type observation struct {
	span      trace.Span
	metrics   operationMetrics
	projectID uuid.UUID
	count     int
	written   int
	start     time.Time
}

// wrote adds n to the messages the operation wrote.
func (o *observation) wrote(n int) {
	if o == nil {
		return
	}
	o.written += n
}

// end records the operation with the error err points to when the caller
// returns, and ends its span. A call that wrote nothing and failed nothing,
// such as a retried import, is not recorded.
func (o *observation) end(ctx context.Context, err *error) {
	if o == nil {
		return
	}
	defer o.span.End()
	result := classify(*err)
	if o.written > 0 || *err != nil {
		o.metrics.record(ctx, o.projectID, o.count, time.Since(o.start), result)
	}
	o.span.SetAttributes(attr.Outcome(result))
	if *err != nil {
		o.span.RecordError(*err)
		o.span.SetStatus(codes.Error, string(result))
	}
}

func sealMetrics(m *storeMetrics) operationMetrics   { return m.seal }
func updateMetrics(m *storeMetrics) operationMetrics { return m.update }

// InsertChatMessages stores new messages with one COPY, in the caller's
// transaction. The caller supplies every ID, so every row is new. The params
// are taken by value and never changed. Run it in a transaction from Begin, and roll back on
// error.
func (t *Transcripts) InsertChatMessages(ctx context.Context, db chatrepo.DBTX, organizationID string, projectID uuid.UUID, params []chatrepo.CreateChatMessageParams) (n int64, err error) {
	if len(params) == 0 {
		return 0, nil
	}
	for _, r := range params {
		if r.ProjectID != projectID {
			return 0, fmt.Errorf("%w: a message belongs to another project", ErrInvalid)
		}
	}
	p, err := t.protector(ctx, db, organizationID, projectID)
	if err != nil {
		return 0, err
	}
	ctx, span := p.observe(ctx, "transcriptstore.InsertChatMessages", sealMetrics, len(params))
	defer span.end(ctx, &err)
	fields := make([]transcriptcrypto.ProtectedFields, len(params))
	for i, r := range params {
		fields[i] = insertedFields(r.Content, r.ContentRaw, r.ToolCalls, r.StorageError)
	}
	writes, err := p.prepare(ctx, fields)
	if err != nil {
		return 0, err
	}
	rows := make([]repo.InsertChatMessagesParams, len(params))
	for i, r := range params {
		rows[i] = insertRow(r, writes[i])
	}
	n, err = p.q.InsertChatMessages(ctx, rows)
	if err != nil {
		return 0, fmt.Errorf("create chat messages: %w", err)
	}
	inserted := make([]insertedMessage, len(params))
	for i, r := range params {
		inserted[i] = insertedMessage{chatID: r.ChatID, messageID: r.ID, write: writes[i]}
	}
	if err := p.finishInserted(ctx, inserted); err != nil {
		return 0, err
	}
	span.wrote(len(params))
	return n, nil
}

// InsertExternalChatMessage stores an imported message unless one with the
// same external message ID is already in the chat. It reports whether it
// inserted.
func (t *Transcripts) InsertExternalChatMessage(ctx context.Context, db chatrepo.DBTX, organizationID string, projectID uuid.UUID, params chatrepo.CreateExternalChatMessageParams) (inserted bool, err error) {
	if params.ProjectID != projectID {
		return false, fmt.Errorf("%w: the message belongs to another project", ErrInvalid)
	}
	p, err := t.protector(ctx, db, organizationID, projectID)
	if err != nil {
		return false, err
	}
	ctx, span := p.observe(ctx, "transcriptstore.InsertExternalChatMessage", sealMetrics, 1)
	defer span.end(ctx, &err)
	writes, err := p.prepare(ctx, []transcriptcrypto.ProtectedFields{insertedFields(params.Content, params.ContentRaw, params.ToolCalls, params.StorageError)})
	if err != nil {
		return false, err
	}
	id, err := p.q.InsertExternalChatMessage(ctx, externalRow(params, writes[0]))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create external chat message: %w", err)
	}
	if err := p.finishInserted(ctx, []insertedMessage{{chatID: params.ChatID, messageID: id, write: writes[0]}}); err != nil {
		return false, err
	}
	span.wrote(1)
	return true, nil
}

// InsertExternalChatMessages stores imported messages in one pipelined batch,
// skipping each whose external message ID is already in its chat, and reports
// which it inserted. It applies the project's mode exactly as
// InsertExternalChatMessage does for one message. Run it in a transaction from
// Begin, and roll back on error.
func (t *Transcripts) InsertExternalChatMessages(ctx context.Context, db pgx.Tx, organizationID string, projectID uuid.UUID, params []chatrepo.CreateExternalChatMessageParams) (inserted []bool, err error) {
	if len(params) == 0 {
		return nil, nil
	}
	for _, r := range params {
		if r.ProjectID != projectID {
			return nil, fmt.Errorf("%w: a message belongs to another project", ErrInvalid)
		}
	}
	p, err := t.protector(ctx, db, organizationID, projectID)
	if err != nil {
		return nil, err
	}
	ctx, span := p.observe(ctx, "transcriptstore.InsertExternalChatMessages", sealMetrics, len(params))
	defer span.end(ctx, &err)
	fields := make([]transcriptcrypto.ProtectedFields, len(params))
	for i, r := range params {
		fields[i] = insertedFields(r.Content, r.ContentRaw, r.ToolCalls, r.StorageError)
	}
	writes := make([]write, 0, len(params))
	for _, run := range canonicalRuns(fields) {
		prepared, err := p.prepare(ctx, fields[run[0]:run[1]])
		if err != nil {
			return nil, err
		}
		writes = append(writes, prepared...)
	}
	rows := make([]batchrepo.InsertExternalChatMessagesParams, len(params))
	for i, r := range params {
		rows[i] = batchrepo.InsertExternalChatMessagesParams(externalRow(r, writes[i]))
	}

	inserted = make([]bool, len(params))
	ids := make([]uuid.UUID, len(params))
	var insertErr error
	batchrepo.New(db).InsertExternalChatMessages(ctx, rows).QueryRow(func(i int, id uuid.UUID, err error) {
		switch {
		case err == nil:
			inserted[i], ids[i] = true, id
		case errors.Is(err, pgx.ErrNoRows):
		case insertErr == nil:
			insertErr = fmt.Errorf("create external chat message: %w", err)
		}
	})
	if insertErr != nil {
		return nil, insertErr
	}

	sealed := make([]insertedMessage, 0, len(params))
	for i, r := range params {
		if inserted[i] {
			sealed = append(sealed, insertedMessage{chatID: r.ChatID, messageID: ids[i], write: writes[i]})
		}
	}
	if err := p.finishInserted(ctx, sealed); err != nil {
		return nil, err
	}
	span.wrote(len(sealed))
	return inserted, nil
}

// UpsertCorrelatedChatMessage stores a message, or promotes the earlier
// LiteLLM row for the same turn to the native-hook source. A promotion changes
// attribution only, so the protected fields, their metadata and their
// transcript stay as they were. found is false when a row for the turn exists
// and cannot be promoted. For an inserted row the returned content and tool
// calls are the params', in every mode. For a promoted one they are read
// through the same rules as every read: the columns in plaintext mode, the
// transcript otherwise, since in encrypted mode the columns are empty.
func (t *Transcripts) UpsertCorrelatedChatMessage(ctx context.Context, db chatrepo.DBTX, organizationID string, projectID uuid.UUID, params chatrepo.UpsertCorrelatedChatMessageParams) (stored chatrepo.UpsertCorrelatedChatMessageRow, found bool, err error) {
	if params.ProjectID != projectID {
		return stored, false, fmt.Errorf("%w: the message belongs to another project", ErrInvalid)
	}
	p, err := t.protector(ctx, db, organizationID, projectID)
	if err != nil {
		return stored, false, err
	}
	ctx, span := p.observe(ctx, "transcriptstore.UpsertCorrelatedChatMessage", sealMetrics, 1)
	defer span.end(ctx, &err)
	writes, err := p.prepare(ctx, []transcriptcrypto.ProtectedFields{insertedFields(params.Content, params.ContentRaw, params.ToolCalls, params.StorageError)})
	if err != nil {
		return stored, false, err
	}
	row, err := p.q.UpsertCorrelatedChatMessage(ctx, correlatedRow(params, writes[0]))
	if errors.Is(err, pgx.ErrNoRows) {
		return stored, false, nil
	}
	if err != nil {
		return stored, false, fmt.Errorf("upsert correlated chat message: %w", err)
	}
	stored = chatrepo.UpsertCorrelatedChatMessageRow(row)
	if !row.Inserted {
		if err := t.openCorrelatedBody(ctx, db, projectID, &stored); err != nil {
			return stored, false, err
		}
		return stored, true, nil
	}
	stored.Content, stored.ToolCalls = params.Content, params.ToolCalls
	if err := p.finishInserted(ctx, []insertedMessage{{chatID: params.ChatID, messageID: row.ID, write: writes[0]}}); err != nil {
		return stored, false, err
	}
	span.wrote(1)
	return stored, true, nil
}

// openCorrelatedBody sets a promoted message's content and tool calls from its
// transcript, for a project that keeps transcripts. A plaintext project keeps
// the columns the upsert returned when they hold a body. Empty columns may be
// a body an encrypted-mode writer kept only in the transcript, so they go
// through the same read rules, which refuse that body rather than serve it
// empty.
func (t *Transcripts) openCorrelatedBody(ctx context.Context, db chatrepo.DBTX, projectID uuid.UUID, row *chatrepo.UpsertCorrelatedChatMessageRow) error {
	keeps := t.KeepsTranscripts(ctx, db, projectID)
	if !keeps && (row.Content != "" || len(row.ToolCalls) > 0) {
		return nil
	}
	body, err := plainrepo.New(db).GetCorrelatedChatMessageBody(ctx, plainrepo.GetCorrelatedChatMessageBodyParams{OpenTranscripts: keeps, ProjectID: projectID, ID: row.ID})
	if err != nil {
		return fmt.Errorf("read correlated chat message body: %w", err)
	}
	joined := []joinedRow{newJoinedRow(bodyOf(row.ID, contentField(&body.Content), toolCallsField(&body.ToolCalls)), body.ChatID, body.TranscriptCiphertext, body.TranscriptCurrent, body.TranscriptBody)}
	if err := t.openChatMessages(ctx, db, projectID, "UpsertCorrelatedChatMessage", joined); err != nil {
		return err
	}
	row.Content, row.ToolCalls = body.Content, body.ToolCalls
	return nil
}

// Beginner opens a transaction.
type Beginner interface {
	Begin(ctx context.Context) (pgx.Tx, error)
}

// Begin loads the transcript key of the project's organization into the
// cache, then opens a transaction on db. Writes through Transcripts open
// their transaction here (Backfill takes the same two steps itself), so
// nothing inside it calls KMS, and a key that will not load fails before
// anything is written. When db can also run queries, such as a held pool
// connection, the mode is read on it. The caller defers Rollback and commits.
func (t *Transcripts) Begin(ctx context.Context, db Beginner, organizationID string, projectID uuid.UUID) (pgx.Tx, error) {
	prepare := t.Prepare
	if conn, ok := db.(DBTX); ok {
		prepare = func(ctx context.Context, organizationID string, projectID uuid.UUID) error {
			return t.prepare(ctx, conn, organizationID, projectID)
		}
	}
	if err := prepare(ctx, organizationID, projectID); err != nil {
		return nil, err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
	}
	return tx, nil
}

// canonicalRuns splits fields, in order, into the [start, end) runs that are
// canonicalized in one query each. Postgres renders a jsonb number without an
// exponent, so a few bytes such as 1e100000 come back as 100,000 digits. A
// message holding such a number gets a run of its own, as a single-row insert
// does, so one query never returns several of them; other messages render
// close to their input size and share a run.
func canonicalRuns(fields []transcriptcrypto.ProtectedFields) [][2]int {
	var runs [][2]int
	for start := 0; start < len(fields); {
		end := start + 1
		if !expandsWhenCanonical(fields[start]) {
			for end < len(fields) && !expandsWhenCanonical(fields[end]) {
				end++
			}
		}
		runs = append(runs, [2]int{start, end})
		start = end
	}
	return runs
}

func expandsWhenCanonical(f transcriptcrypto.ProtectedFields) bool {
	return hasExponentNumber(f.ContentRaw) || hasExponentNumber(f.ToolCalls) || hasExponentNumber(f.ToolCallSummaries)
}

// hasExponentNumber reports whether a JSON document holds a number written
// with an exponent, outside any string. An exponent marker directly follows a
// digit; the e of true and false does not.
func hasExponentNumber(doc []byte) bool {
	inString, escaped := false, false
	for i, c := range doc {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case (c == 'e' || c == 'E') && i > 0 && doc[i-1] >= '0' && doc[i-1] <= '9':
			return true
		}
	}
	return false
}

// canonicalAll returns each message's fields with their JSON in the text form
// Postgres stores for jsonb, in one query.
func canonicalAll(ctx context.Context, q *repo.Queries, fields []transcriptcrypto.ProtectedFields) ([]transcriptcrypto.ProtectedFields, error) {
	type jsonFields struct {
		ContentRaw        json.RawMessage `json:"content_raw,omitempty"`
		ToolCalls         json.RawMessage `json:"tool_calls,omitempty"`
		ToolCallSummaries json.RawMessage `json:"tool_call_summaries,omitempty"`
	}
	batch := make([]jsonFields, len(fields))
	for i, f := range fields {
		batch[i] = jsonFields{ContentRaw: f.ContentRaw, ToolCalls: f.ToolCalls, ToolCallSummaries: f.ToolCallSummaries}
	}
	encoded, err := json.Marshal(batch)
	if err != nil {
		return nil, fmt.Errorf("%w: protected fields hold invalid JSON", ErrInvalid)
	}
	rows, err := q.CanonicalJSON(ctx, encoded)
	if err != nil {
		return nil, safe(err)
	}
	if len(rows) != len(fields) {
		return nil, ErrInvalid
	}
	out := make([]transcriptcrypto.ProtectedFields, len(fields))
	for i, row := range rows {
		f := fields[row.Idx]
		f.ContentRaw, f.ToolCalls, f.ToolCallSummaries = orNil(row.ContentRaw), orNil(row.ToolCalls), orNil(row.ToolCallSummaries)
		out[i] = f
	}
	return out, nil
}

// orNil reads CanonicalJSON's empty string, which no JSON value is, as NULL.
func orNil(v string) []byte {
	if v == "" {
		return nil
	}
	return []byte(v)
}

// insertedFields are the protected fields a new row is written with: an
// insert writes no tool outcome notes or summaries.
func insertedFields(content string, raw, toolCalls []byte, storageError pgtype.Text) transcriptcrypto.ProtectedFields {
	return message(content, raw, toolCalls, pgtype.Text{String: "", Valid: false}, nil, storageError)
}

func insertRow(r chatrepo.CreateChatMessageParams, w write) repo.InsertChatMessagesParams {
	return repo.InsertChatMessagesParams{
		ID: r.ID, ChatID: r.ChatID, Role: r.Role, ProjectID: r.ProjectID,
		Content: w.stored.Content, ContentRaw: w.stored.ContentRaw, ContentAssetUrl: r.ContentAssetUrl,
		StorageError: optionalText(w.stored.StorageError), Model: r.Model, MessageID: r.MessageID,
		ToolCallID: r.ToolCallID, UserID: r.UserID, ExternalUserID: r.ExternalUserID,
		FinishReason: r.FinishReason, ToolCalls: w.stored.ToolCalls, PromptTokens: r.PromptTokens,
		CompletionTokens: r.CompletionTokens, TotalTokens: r.TotalTokens, Origin: r.Origin,
		UserAgent: r.UserAgent, IpAddress: r.IpAddress, Source: r.Source, ContentHash: r.ContentHash,
		Generation: r.Generation, Replayed: r.Replayed, CreatedAt: r.CreatedAt,
		ToolCallCount: w.meta.toolCallCount, ContentBytes: w.meta.contentBytes,
		ContentRawBytes: w.meta.contentRawBytes, ToolCallsBytes: w.meta.toolCallsBytes,
	}
}

func externalRow(r chatrepo.CreateExternalChatMessageParams, w write) repo.InsertExternalChatMessageParams {
	return repo.InsertExternalChatMessageParams{
		ID: r.ID, ChatID: r.ChatID, Role: r.Role, ProjectID: r.ProjectID,
		Content: w.stored.Content, ContentRaw: w.stored.ContentRaw, ContentAssetUrl: r.ContentAssetUrl,
		StorageError: optionalText(w.stored.StorageError), Model: r.Model, MessageID: r.MessageID,
		ToolCallID: r.ToolCallID, UserID: r.UserID, ExternalUserID: r.ExternalUserID,
		ExternalMessageID: r.ExternalMessageID, FinishReason: r.FinishReason, ToolCalls: w.stored.ToolCalls,
		PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens, TotalTokens: r.TotalTokens,
		Origin: r.Origin, UserAgent: r.UserAgent, IpAddress: r.IpAddress, Source: r.Source,
		ContentHash: r.ContentHash, Generation: r.Generation, CreatedAt: r.CreatedAt,
		ToolCallCount: w.meta.toolCallCount, ContentBytes: w.meta.contentBytes,
		ContentRawBytes: w.meta.contentRawBytes, ToolCallsBytes: w.meta.toolCallsBytes,
	}
}

func correlatedRow(r chatrepo.UpsertCorrelatedChatMessageParams, w write) repo.UpsertCorrelatedChatMessageParams {
	return repo.UpsertCorrelatedChatMessageParams{
		ID: r.ID, ChatID: r.ChatID, Role: r.Role, ProjectID: r.ProjectID,
		Content: w.stored.Content, ContentRaw: w.stored.ContentRaw, ContentAssetUrl: r.ContentAssetUrl,
		StorageError: optionalText(w.stored.StorageError), Model: r.Model, MessageID: r.MessageID,
		ToolCallID: r.ToolCallID, UserID: r.UserID, ExternalUserID: r.ExternalUserID,
		ExternalMessageID: r.ExternalMessageID, FinishReason: r.FinishReason, ToolCalls: w.stored.ToolCalls,
		PromptTokens: r.PromptTokens, CompletionTokens: r.CompletionTokens, TotalTokens: r.TotalTokens,
		Origin: r.Origin, UserAgent: r.UserAgent, IpAddress: r.IpAddress, Source: r.Source,
		ContentHash: r.ContentHash, Generation: r.Generation, Replayed: r.Replayed, CreatedAt: r.CreatedAt,
		ToolCallCount: w.meta.toolCallCount, ContentBytes: w.meta.contentBytes,
		ContentRawBytes: w.meta.contentRawBytes, ToolCallsBytes: w.meta.toolCallsBytes,
	}
}
