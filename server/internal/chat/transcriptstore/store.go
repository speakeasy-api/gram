// Package transcriptstore maintains encrypted transcripts. Coverage never
// implies plaintext removal; this package never updates message source fields.
package transcriptstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"reflect"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	chatrepo "github.com/speakeasy-api/gram/server/internal/chat/repo"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

var (
	ErrNotFound = errors.New("message or transcript not found")
	ErrStale    = errors.New("transcript is stale")
	ErrInvalid  = errors.New("invalid transcript store arguments")
	// ErrUnsupported reports a storage mode that is not available yet.
	ErrUnsupported = errors.New("transcript storage mode not supported yet")
	// ErrMissingTranscript reports an encrypted-mode message with no current
	// transcript: its protected fields exist nowhere else, so nothing can be served or
	// changed.
	ErrMissingTranscript = errors.New("message has no current encrypted transcript")
)

type Store struct {
	db      *pgxpool.Pool
	logger  *slog.Logger
	service *orgencryption.Service
	tracer  trace.Tracer
	metrics *storeMetrics
}

func New(db *pgxpool.Pool, service *orgencryption.Service, logger *slog.Logger, tracerProvider trace.TracerProvider, meterProvider metric.MeterProvider) (*Store, error) {
	if db == nil || service == nil || logger == nil || tracerProvider == nil || meterProvider == nil {
		return nil, ErrInvalid
	}
	metrics, err := newStoreMetrics(meterProvider)
	if err != nil {
		return nil, err
	}
	return &Store{
		db:      db,
		logger:  logger.With(attr.SlogComponent("transcriptstore")),
		service: service,
		tracer:  tracerProvider.Tracer(instrumentationName),
		metrics: metrics,
	}, nil
}

// operationError names the cause of a failed operation as transcriptcrypto.Cause
// does, and hides the database's and provider's own text, which can quote a
// message. errors.Is still finds the wrapped error.
type operationError struct{ cause error }

func (e *operationError) Error() string {
	return "transcript store operation failed: " + transcriptcrypto.Cause(e.cause)
}
func (e *operationError) Unwrap() error { return e.cause }
func safe(err error) error {
	if err == nil {
		return nil
	}
	return &operationError{cause: err}
}
func project(id uuid.UUID) uuid.NullUUID { return uuid.NullUUID{UUID: id, Valid: true} }
func message(content string, raw, calls []byte, notes pgtype.Text, summaries []byte, storageError pgtype.Text) transcriptcrypto.ProtectedFields {
	m := transcriptcrypto.ProtectedFields{StorageError: nil, Content: content, ContentRaw: raw, ToolCalls: calls, ToolOutcomeNotes: nil, ToolCallSummaries: summaries}
	if storageError.Valid {
		m.StorageError = &storageError.String
	}
	if notes.Valid {
		m.ToolOutcomeNotes = &notes.String
	}
	return m
}

// Prepare unwraps the organization's active transcript key into the process's
// committed key cache through the pool. Call it before opening the transaction
// that ResealChatMessages or a write will use: neither calls KMS, and they fail with
// orgencryption.ErrKeyNotWarm when the key is not cached. A warm cache needs
// no KMS call here either. A failed early refresh of a key that is still
// cached is not an error. Any error it returns means the key is not cached, so
// they would fail too. They still read the configuration in their
// transaction and fails closed on its own.
func (s *Store) Prepare(ctx context.Context, organizationID string) error {
	if organizationID == "" {
		return ErrInvalid
	}
	ctx, span := s.tracer.Start(ctx, "transcriptstore.Prepare", trace.WithAttributes(attr.OrganizationID(organizationID)))
	defer span.End()

	if err := s.service.Warm(ctx, organizationID, orgencryption.UseCaseChatTranscripts); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, string(classify(err)))
		return safe(err)
	}
	return nil
}

// ResealChatMessages reseals each message's transcript from its plaintext row, as shadow
// mode does: an existing transcript is replaced, and the metadata is
// measured again. It is the same lock, prepare and seal
// steps as an update, in one statement each for the whole batch, with the
// metadata as the only column written, since the row already holds its
// fields. It uses the caller's transaction and never
// calls KMS: run Prepare before opening it. The caller must roll back on
// error; a batch is not an independently committed unit. IDs are
// deduplicated and locked in sorted order, and a missing one is ErrNotFound.
// A message whose body is only in
// its transcript, as encrypted mode writes it, is left as it is: its columns
// are empty, so resealing from them would replace the only copy of the body.
func (s *Store) ResealChatMessages(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID, messageIDs []uuid.UUID) error {
	ids := slices.Clone(messageIDs)
	slices.SortFunc(ids, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })
	ids = slices.Compact(ids)
	_, err := s.reseal(ctx, db, organizationID, projectID, ids, failOnMissing, rewriteMatching)
	return err
}

// missingMessages is what a reseal does about a message that does not exist
// in the project.
type missingMessages bool

const (
	failOnMissing missingMessages = false
	skipMissing   missingMessages = true
)

// matchingTranscripts is what a reseal does about a message whose transcript
// already holds what the reseal would write.
type matchingTranscripts bool

const (
	rewriteMatching matchingTranscripts = false
	keepMatching    matchingTranscripts = true
)

// reseal is ResealChatMessages for messageIDs without duplicates. It reports
// how many transcripts it wrote; the other messages keep their body only in
// their transcript, are missing, or with keepMatching, already have a
// transcript that matches their row.
func (s *Store) reseal(ctx context.Context, db repo.DBTX, organizationID string, projectID uuid.UUID, messageIDs []uuid.UUID, missing missingMessages, matching matchingTranscripts) (resealed int, err error) {
	if len(messageIDs) == 0 {
		return 0, nil
	}
	// Reject bad arguments before telemetry so a misused store fails closed
	// with ErrInvalid instead of touching uninitialized tracer or metrics.
	p, err := s.protector(db, organizationID, projectID, ModeShadow)
	if err != nil {
		return 0, err
	}
	ctx, span := p.observe(ctx, "transcriptstore.ResealChatMessages", sealMetrics, len(messageIDs))
	defer span.end(ctx, &err)
	found, err := p.q.LockChatMessages(ctx, repo.LockChatMessagesParams{MessageIds: messageIDs, ProjectID: project(projectID), OrganizationID: organizationID})
	if err != nil {
		return 0, safe(err)
	}
	if missing == failOnMissing && len(found) != len(messageIDs) {
		return 0, ErrNotFound
	}
	rows := make([]repo.ChatMessage, 0, len(found))
	fields := make([]transcriptcrypto.ProtectedFields, 0, len(found))
	for _, row := range found {
		if transcriptOnly(row.ChatMessage, row.HasTranscript) {
			continue
		}
		rows = append(rows, row.ChatMessage)
		fields = append(fields, protectedFieldsOf(row.ChatMessage))
	}
	if len(rows) == 0 {
		return 0, nil
	}
	writes, err := p.prepare(ctx, fields)
	if err != nil {
		return 0, err
	}
	keep := map[uuid.UUID]bool{}
	if matching == keepMatching {
		keep, err = p.matching(ctx, rows, writes)
		if err != nil {
			return 0, err
		}
	}
	resealed, err = p.resealLocked(ctx, rows, writes, keep)
	if err != nil {
		return 0, err
	}
	span.wrote(resealed)
	return resealed, nil
}

// matching reports which locked rows already have a current-format transcript
// that decrypts to what writes would seal. One that cannot be decrypted does
// not match, so the reseal replaces it.
func (p *protector) matching(ctx context.Context, rows []repo.ChatMessage, writes []write) (map[uuid.UUID]bool, error) {
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.ID
	}
	current, err := p.q.CurrentCiphertexts(ctx, repo.CurrentCiphertextsParams{MessageIds: ids, ProjectID: p.projectID, OrganizationID: p.organizationID})
	if err != nil {
		return nil, safe(err)
	}
	ciphertexts := make(map[uuid.UUID]string, len(current))
	for _, c := range current {
		ciphertexts[c.MessageID] = c.Ciphertext
	}

	keep := make(map[uuid.UUID]bool, len(current))
	for i, row := range rows {
		ciphertext, ok := ciphertexts[row.ID]
		if !ok {
			continue
		}
		opened, err := p.codec.Decrypt(ctx, transcriptcrypto.Identity{ProjectID: p.projectID, ChatID: row.ChatID, MessageID: row.ID}, ciphertext)
		if err != nil {
			continue
		}
		keep[row.ID] = sameProtectedFields(opened, writes[i].sealed)
	}
	return keep, nil
}

// resealLocked writes the metadata of locked rows whose protected fields are
// already in place, and the transcripts of those not in keep. It reports how
// many transcripts it wrote. The metadata write leaves alone a row that already
// holds it.
func (p *protector) resealLocked(ctx context.Context, rows []repo.ChatMessage, writes []write, keep map[uuid.UUID]bool) (int, error) {
	meta := repo.UpdateMessagesMetadataParams{
		MessageIds:      make([]uuid.UUID, len(rows)),
		ToolCallCounts:  make([]int32, len(rows)),
		ContentBytes:    make([]int32, len(rows)),
		ContentRawBytes: make([]int32, len(rows)),
		ToolCallsBytes:  make([]int32, len(rows)),
		ProjectID:       p.projectID,
		OrganizationID:  p.organizationID,
	}
	sealIDs := make([]uuid.UUID, 0, len(rows))
	ciphertexts := make([]string, 0, len(rows))
	for i, row := range rows {
		meta.MessageIds[i] = row.ID
		meta.ToolCallCounts[i] = writes[i].meta.toolCallCount
		meta.ContentBytes[i] = writes[i].meta.contentBytes
		meta.ContentRawBytes[i] = writes[i].meta.contentRawBytes
		meta.ToolCallsBytes[i] = writes[i].meta.toolCallsBytes
		if keep[row.ID] {
			continue
		}
		ciphertext, err := p.codec.Encrypt(ctx, transcriptcrypto.Identity{ProjectID: p.projectID, ChatID: row.ChatID, MessageID: row.ID}, writes[i].sealed)
		if err != nil {
			return 0, safe(err)
		}
		sealIDs = append(sealIDs, row.ID)
		ciphertexts = append(ciphertexts, ciphertext)
	}
	if err := p.q.UpdateMessagesMetadata(ctx, meta); err != nil {
		return 0, safe(err)
	}
	if len(sealIDs) == 0 {
		return 0, nil
	}
	sealed, err := p.q.SealTranscripts(ctx, repo.SealTranscriptsParams{
		ProjectID:      p.projectID,
		OrganizationID: p.organizationID,
		MessageIds:     sealIDs,
		Ciphertexts:    ciphertexts,
	})
	if err != nil {
		return 0, safe(err)
	}
	if sealed != int64(len(sealIDs)) {
		return 0, ErrNotFound
	}
	return len(sealIDs), nil
}

// transcriptOnly reports whether a locked row keeps its body only in its
// transcript, as encrypted mode writes it: every protected column is empty
// while the metadata, measured from the full body, counts bytes. The metadata
// does not measure the notes, the summaries or the storage error, so a measured
// empty row with a current transcript counts too: the transcript can hold the
// only copy of those, and resealing it from an empty row could only lose them.
// A row with only some columns emptied, as a write that bypassed the
// application can leave it, is resealed from what it holds.
func transcriptOnly(m repo.ChatMessage, hasTranscript bool) bool {
	if !isEmptyBody(protectedFieldsOf(m)) {
		return false
	}
	if m.ContentBytes.Int32 > 0 || m.ToolCallsBytes.Int32 > 0 || m.ContentRawBytes.Int32 > 0 {
		return true
	}
	return hasTranscript && m.ContentBytes.Valid
}

// UpdateChatMessage is the shadow-mode message update with a trace span and
// metrics; see Transcripts.UpdateChatMessage.
func (s *Store) UpdateChatMessage(ctx context.Context, db repo.DBTX, organizationID string, projectID, chatID, messageID uuid.UUID, apply func(*chatrepo.ChatMessage) error) (bool, error) {
	p, err := s.protector(db, organizationID, projectID, ModeShadow)
	if err != nil {
		return false, err
	}
	return p.update(ctx, chatID, messageID, apply)
}

// updatableColumns are the chat_messages fields an update may change: the six
// protected fields and the other columns that change with them. apply gets
// the whole row but may change only these.
var updatableColumns = map[string]bool{
	"Content": true, "ContentRaw": true, "ToolCalls": true, "ToolOutcomeNotes": true,
	"ToolCallSummaries": true, "StorageError": true,
	"ToolOutcome": true, "FinishReason": true, "ContentHash": true, "RiskAnalyzedAt": true,
}

// update is the one read-modify-write of an existing message, in every mode.
// It locks the row and its transcript, hands apply the whole row with its
// protected fields filled in (from the decrypted transcript, outside plaintext
// mode), and when apply changed anything writes the row with its metadata and,
// outside plaintext mode, the encrypted transcript, all from that one value in
// the caller's transaction. In shadow mode a missing or disagreeing
// transcript is logged and the plaintext row is used. In encrypted mode the
// transcript is the only copy: it must exist, and the protected fields are
// written empty. The caller runs Prepare before opening the transaction and
// rolls back on error.
func (p *protector) update(ctx context.Context, chatID, messageID uuid.UUID, apply func(*chatrepo.ChatMessage) error) (changed bool, err error) {
	if chatID == uuid.Nil || messageID == uuid.Nil || apply == nil {
		return false, ErrInvalid
	}
	ctx, span := p.observe(ctx, "transcriptstore.UpdateChatMessage", updateMetrics, 1)
	defer span.end(ctx, &err)
	// Every update counts, changed or not, as one checked message.
	span.wrote(1)
	return p.updateRow(ctx, chatID, messageID, apply)
}

func (p *protector) updateRow(ctx context.Context, chatID, messageID uuid.UUID, apply func(*chatrepo.ChatMessage) error) (bool, error) {
	row, err := lockChatMessage(ctx, p.q, p.organizationID, p.projectID, messageID)
	if err != nil {
		return false, err
	}
	if row.ChatID != chatID {
		return false, ErrNotFound
	}
	// A plaintext-mode update sees empty columns for a body kept only in its
	// transcript. Updating from them would hand apply an empty body and
	// rewrite the metadata from it, so later reads would serve the message as
	// empty. Refuse it, as reads do.
	if !p.rules.sealsTranscript && transcriptOnly(row, false) {
		return false, ErrTranscriptNotOpened
	}
	fields, consistent, err := p.hydrate(ctx, row)
	if err != nil {
		return false, err
	}
	before := WithProtectedFields(chatrepo.ChatMessage(row), fields)
	after := cloneRow(before)
	if err := apply(&after); err != nil {
		return false, fmt.Errorf("apply message change: %w", err)
	}
	if field := changedReadOnlyField(before, after); field != "" {
		return false, fmt.Errorf("%w: an update cannot change %s", ErrInvalid, field)
	}
	// In encrypted mode a row still holding plaintext (sealed in shadow mode)
	// is emptied even when apply changes nothing.
	populated := !p.rules.writesPlaintextColumns && !sameProtectedFields(protectedFieldsOf(row), emptyProtectedFields)
	if sameRow(before, after) && !populated {
		if consistent {
			p.check(ctx, outcomeSuccess)
		}
		return false, nil
	}
	writes, err := p.prepare(ctx, []transcriptcrypto.ProtectedFields{protectedFieldsOf(repo.ChatMessage(after))})
	if err != nil {
		return false, err
	}
	w := writes[0]
	written, err := p.q.WriteChatMessage(ctx, writeParams(p.projectID, WithProtectedFields(after, w.stored), w.meta))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, safe(err)
	}
	if err := p.finish(ctx, written.ChatID, written.ID, w); err != nil {
		return false, err
	}
	return true, p.sanityCheck(ctx, written, w, consistent)
}

// emptyProtectedFields is what the plaintext columns hold in encrypted mode: content is
// NOT NULL, so it is the empty string; every other field is NULL.
var emptyProtectedFields = transcriptcrypto.ProtectedFields{Content: "", ContentRaw: nil, ToolCalls: nil, ToolOutcomeNotes: nil, ToolCallSummaries: nil, StorageError: nil}

// cloneRow copies the row so apply cannot change the original through a shared
// slice.
func cloneRow(m chatrepo.ChatMessage) chatrepo.ChatMessage {
	c := m
	c.ContentRaw = bytes.Clone(m.ContentRaw)
	c.ToolCalls = bytes.Clone(m.ToolCalls)
	c.ToolCallSummaries = bytes.Clone(m.ToolCallSummaries)
	c.ContentHash = bytes.Clone(m.ContentHash)
	return c
}

// changedReadOnlyField names the first field apply changed that an update may
// not write, or returns "".
func changedReadOnlyField(before, after chatrepo.ChatMessage) string {
	b, a := reflect.ValueOf(before), reflect.ValueOf(after)
	for i := range b.NumField() {
		name := b.Type().Field(i).Name
		if updatableColumns[name] {
			continue
		}
		if !reflect.DeepEqual(b.Field(i).Interface(), a.Field(i).Interface()) {
			return name
		}
	}
	return ""
}

// jsonColumns are the updatable columns compared by JSON value, ignoring
// formatting and key order.
var jsonColumns = map[string]bool{"ContentRaw": true, "ToolCalls": true, "ToolCallSummaries": true}

// sameRow reports whether apply left every updatable column as it was. It
// walks updatableColumns, so a column added there is compared here too.
func sameRow(before, after chatrepo.ChatMessage) bool {
	b, a := reflect.ValueOf(before), reflect.ValueOf(after)
	for name := range updatableColumns {
		x, y := b.FieldByName(name).Interface(), a.FieldByName(name).Interface()
		xb, xIsBytes := x.([]byte)
		yb, yIsBytes := y.([]byte)
		if xIsBytes && yIsBytes && jsonColumns[name] {
			if !sameJSON(xb, yb) {
				return false
			}
			continue
		}
		if xIsBytes && yIsBytes {
			if !bytes.Equal(xb, yb) {
				return false
			}
			continue
		}
		xt, xIsText := x.(pgtype.Text)
		yt, yIsText := y.(pgtype.Text)
		if xIsText && yIsText {
			// A NULL text's String is ignored, as Postgres ignores it.
			if xt.Valid != yt.Valid || (xt.Valid && xt.String != yt.String) {
				return false
			}
			continue
		}
		if !reflect.DeepEqual(x, y) {
			return false
		}
	}
	return true
}

func writeParams(projectID uuid.UUID, m chatrepo.ChatMessage, meta metadata) repo.WriteChatMessageParams {
	return repo.WriteChatMessageParams{
		ToolCallCount:     meta.toolCallCount,
		ContentBytes:      meta.contentBytes,
		ContentRawBytes:   meta.contentRawBytes,
		ToolCallsBytes:    meta.toolCallsBytes,
		MessageID:         m.ID,
		ProjectID:         project(projectID),
		Content:           m.Content,
		ContentRaw:        m.ContentRaw,
		ToolCalls:         m.ToolCalls,
		ToolOutcomeNotes:  m.ToolOutcomeNotes,
		ToolCallSummaries: m.ToolCallSummaries,
		StorageError:      m.StorageError,
		ToolOutcome:       m.ToolOutcome,
		FinishReason:      m.FinishReason,
		ContentHash:       m.ContentHash,
		RiskAnalyzedAt:    m.RiskAnalyzedAt,
	}
}

// sanityCheck compares what was just stored with the write it came from: the
// columns Postgres returned with w.stored and, outside plaintext mode, the
// transcript read back and decrypted with w.sealed. A difference is logged
// with each field's size and nullness, never its contents, and counted; it
// does not fail the update.
func (p *protector) sanityCheck(ctx context.Context, row repo.ChatMessage, w write, consistent bool) error {
	if !p.rules.sealsTranscript {
		return nil
	}
	s := p.store
	ciphertext, err := p.q.CurrentCiphertext(ctx, repo.CurrentCiphertextParams{MessageID: row.ID, ProjectID: p.projectID, OrganizationID: p.organizationID})
	if err != nil {
		p.check(ctx, outcomeError)
		return safe(err)
	}
	opened, err := p.codec.Decrypt(ctx, transcriptcrypto.Identity{ProjectID: p.projectID, ChatID: row.ChatID, MessageID: row.ID}, ciphertext)
	if err != nil {
		p.check(ctx, outcomeError)
		return safe(err)
	}
	mismatch := describeMismatch(opened, w.sealed)
	mismatch = append(mismatch, describeMismatch(w.stored, protectedFieldsOf(row))...)
	if len(mismatch) > 0 {
		s.logger.ErrorContext(ctx, "sanity check: stored transcript or row does not match the protected fields just written",
			attr.SlogProjectID(p.projectID.String()), attr.SlogMessageID(row.ID.String()), attr.SlogTranscriptShadowMismatch(mismatch))
		p.check(ctx, outcomeSanityMismatch)
		return nil
	}
	if consistent {
		p.check(ctx, outcomeSuccess)
	}
	return nil
}

// check counts one consistency check result. Without a store (plaintext mode)
// there are no metrics to count in.
func (p *protector) check(ctx context.Context, result outcome) {
	if p.store == nil {
		return
	}
	p.store.metrics.check(ctx, p.projectID, result)
}

// hydrate returns the protected fields an update starts from. In plaintext
// mode that is the row. Otherwise it is the row with its protected fields
// replaced by the decrypted transcript, locked until the transaction ends. In
// shadow mode the two hold the same protected fields, so this is redundant,
// but it is the path an encrypted-only project takes, so both modes run the
// same code. A message without a transcript (none yet, or only a legacy one)
// or with one that disagrees with the plaintext row starts from the plaintext
// row, which stays the source of truth while both copies exist. Both cases
// are logged as errors and counted; consistent is false for them.
func (p *protector) hydrate(ctx context.Context, row repo.ChatMessage) (fields transcriptcrypto.ProtectedFields, consistent bool, err error) {
	plain := protectedFieldsOf(row)
	if !p.rules.sealsTranscript {
		return plain, true, nil
	}
	// The caller locked the message, so locking its transcript now keeps the
	// message-then-transcript order.
	ciphertext, err := currentCiphertext(ctx, p.q, p.organizationID, p.projectID, row.ID)
	if err != nil {
		p.check(ctx, outcomeError)
		return plain, false, err
	}
	id := transcriptcrypto.Identity{ProjectID: p.projectID, ChatID: row.ChatID, MessageID: row.ID}
	o, err := p.store.resolve(ctx, p.codec, p.rules, "update", id, plain, isEmptyBody(plain), ciphertext, asIs)
	if p.rules.missingTranscriptError != nil && errors.Is(err, p.rules.missingTranscriptError) {
		p.check(ctx, outcomeMissingTranscript)
		return plain, false, err
	}
	if err != nil {
		p.check(ctx, outcomeError)
		return plain, false, err
	}
	if o.outcome == outcomePlaintextFallback {
		p.store.logger.ErrorContext(ctx, "message has no current encrypted transcript to update, using the plaintext row",
			attr.SlogProjectID(p.projectID.String()), attr.SlogMessageID(row.ID.String()))
		p.check(ctx, outcomeMissingTranscript)
		return plain, false, nil
	}
	if o.outcome == outcomeStale {
		p.check(ctx, outcomeHydrateMismatch)
		return plain, false, nil
	}
	return o.fields, true, nil
}

// fieldMismatch describes one protected field that differs between the plaintext
// row and the transcript, by size and nullness only: logging the values would
// copy the plaintext the transcript protects into the logs.
type fieldMismatch struct {
	Field           string `json:"field"`
	PlaintextBytes  int    `json:"plaintext_bytes"`
	TranscriptBytes int    `json:"transcript_bytes"`
	PlaintextNull   bool   `json:"plaintext_null"`
	TranscriptNull  bool   `json:"transcript_null"`
}

// describeMismatch lists the fields on which the transcript and the plaintext
// row differ, with their sizes and nullness.
func describeMismatch(transcript, plain transcriptcrypto.ProtectedFields) []fieldMismatch {
	var mismatches []fieldMismatch
	for _, field := range differingFields(transcript, plain) {
		m := fieldMismatch{Field: field, PlaintextBytes: 0, TranscriptBytes: 0, PlaintextNull: false, TranscriptNull: false}
		switch field {
		case "content":
			m.PlaintextBytes, m.TranscriptBytes = len(plain.Content), len(transcript.Content)
		case "content_raw":
			m.PlaintextBytes, m.TranscriptBytes = len(plain.ContentRaw), len(transcript.ContentRaw)
			m.PlaintextNull, m.TranscriptNull = plain.ContentRaw == nil, transcript.ContentRaw == nil
		case "tool_calls":
			m.PlaintextBytes, m.TranscriptBytes = len(plain.ToolCalls), len(transcript.ToolCalls)
			m.PlaintextNull, m.TranscriptNull = plain.ToolCalls == nil, transcript.ToolCalls == nil
		case "tool_outcome_notes":
			m.PlaintextBytes, m.PlaintextNull = textSize(plain.ToolOutcomeNotes)
			m.TranscriptBytes, m.TranscriptNull = textSize(transcript.ToolOutcomeNotes)
		case "tool_call_summaries":
			m.PlaintextBytes, m.TranscriptBytes = len(plain.ToolCallSummaries), len(transcript.ToolCallSummaries)
			m.PlaintextNull, m.TranscriptNull = plain.ToolCallSummaries == nil, transcript.ToolCallSummaries == nil
		case "storage_error":
			m.PlaintextBytes, m.PlaintextNull = textSize(plain.StorageError)
			m.TranscriptBytes, m.TranscriptNull = textSize(transcript.StorageError)
		}
		mismatches = append(mismatches, m)
	}
	return mismatches
}

func textSize(v *string) (int, bool) {
	if v == nil {
		return 0, true
	}
	return len(*v), false
}

// differingFields names the protected fields on which two messages differ, with the
// same comparison Load uses. It never returns their contents.
func differingFields(a, b transcriptcrypto.ProtectedFields) []string {
	var fields []string
	if a.Content != b.Content {
		fields = append(fields, "content")
	}
	if !sameJSON(a.ContentRaw, b.ContentRaw) {
		fields = append(fields, "content_raw")
	}
	if !sameJSON(a.ToolCalls, b.ToolCalls) {
		fields = append(fields, "tool_calls")
	}
	if !reflect.DeepEqual(a.ToolOutcomeNotes, b.ToolOutcomeNotes) {
		fields = append(fields, "tool_outcome_notes")
	}
	if !sameJSON(a.ToolCallSummaries, b.ToolCallSummaries) {
		fields = append(fields, "tool_call_summaries")
	}
	if !reflect.DeepEqual(a.StorageError, b.StorageError) {
		fields = append(fields, "storage_error")
	}
	return fields
}

// lockChatMessage locks the message row until the caller's transaction ends.
// Take its transcript, if needed, only after it, with currentCiphertext: that
// is the order a chat deletion locks them in, so the two cannot deadlock.
func lockChatMessage(ctx context.Context, q *repo.Queries, organizationID string, projectID, messageID uuid.UUID) (repo.ChatMessage, error) {
	row, err := q.LockChatMessage(ctx, repo.LockChatMessageParams{MessageID: messageID, ProjectID: project(projectID), OrganizationID: organizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return repo.ChatMessage{}, ErrNotFound
	}
	if err != nil {
		return repo.ChatMessage{}, safe(err)
	}
	return row.ChatMessage, nil
}

// currentCiphertext locks and returns the current transcript of a message the
// caller has locked. It is "" when the message has none, or only a legacy one
// with source_hash, which is not current (a real ciphertext is never empty).
func currentCiphertext(ctx context.Context, q *repo.Queries, organizationID string, projectID, messageID uuid.UUID) (string, error) {
	ciphertext, err := q.CurrentCiphertext(ctx, repo.CurrentCiphertextParams{MessageID: messageID, ProjectID: projectID, OrganizationID: organizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", safe(err)
	}
	return ciphertext, nil
}

func protectedFieldsOf(m repo.ChatMessage) transcriptcrypto.ProtectedFields {
	return message(m.Content, m.ContentRaw, m.ToolCalls, m.ToolOutcomeNotes, m.ToolCallSummaries, m.StorageError)
}

// sealTranscript encrypts protected fields as the transcript of the locked
// message and writes it.
func sealTranscript(ctx context.Context, q *repo.Queries, codec *transcriptcrypto.Codec, organizationID string, projectID, chatID, messageID uuid.UUID, fields transcriptcrypto.ProtectedFields) error {
	ciphertext, err := codec.Encrypt(ctx, transcriptcrypto.Identity{ProjectID: projectID, ChatID: chatID, MessageID: messageID}, fields)
	if err != nil {
		return safe(err)
	}
	n, err := q.SealTranscript(ctx, repo.SealTranscriptParams{
		MessageID:      messageID,
		ProjectID:      projectID,
		OrganizationID: organizationID,
		Ciphertext:     ciphertext,
	})
	if err != nil {
		return safe(err)
	}
	if n != 1 {
		return ErrNotFound
	}
	return nil
}

// Load is the strict single-message check that tests and tools use: it refuses
// missing and legacy transcripts, and stale ones, a transcript that decrypts to
// anything but the current protected fields. Readers go through Transcripts, which serves
// plaintext instead.
func (s *Store) Load(ctx context.Context, organizationID string, projectID, messageID uuid.UUID) (transcriptcrypto.ProtectedFields, error) {
	var zero transcriptcrypto.ProtectedFields
	if organizationID == "" || projectID == uuid.Nil || messageID == uuid.Nil {
		return zero, ErrInvalid
	}
	row, err := repo.New(s.db).Load(ctx, repo.LoadParams{MessageID: messageID, ProjectID: project(projectID), OrganizationID: organizationID})
	if errors.Is(err, pgx.ErrNoRows) {
		return zero, ErrNotFound
	}
	if err != nil {
		return zero, safe(err)
	}
	codec, err := transcriptcrypto.New(s.service, organizationID)
	if err != nil {
		return zero, safe(err)
	}
	opened, err := codec.Decrypt(ctx, transcriptcrypto.Identity{ProjectID: projectID, ChatID: row.ChatID, MessageID: messageID}, row.Ciphertext)
	if err != nil {
		return zero, safe(err)
	}
	source := message(row.Content, row.ContentRaw, row.ToolCalls, row.ToolOutcomeNotes, row.ToolCallSummaries, row.StorageError)
	if !sameProtectedFields(opened, source) {
		return zero, ErrStale
	}
	return opened, nil
}

// opening is what a read or update serves for one message, and why: the decrypted
// transcript (success), or the plaintext row when the message has no
// transcript (plaintext_fallback) or its transcript disagrees (stale).
type opening struct {
	fields  transcriptcrypto.ProtectedFields
	outcome outcome
}

// resolve decides what one message serves, on reads and updates alike: its
// decrypted transcript, or in shadow mode its plaintext row when the
// transcript is missing (plaintext_fallback) or disagrees with the row
// (stale), since the plaintext stays the source of truth while both copies
// exist. In encrypted mode the plaintext row is empty, so the transcript is
// served without comparison, and a missing one is ErrMissingTranscript. In
// shadow mode an empty plaintext row is served its transcript too, since an
// encrypted writer left it. A
// transcript that cannot be decrypted is an error in every mode. ciphertext
// is "" when the message has no current transcript. view turns the decrypted
// transcript into what the caller loaded before it is compared or served: a
// read that loads some fields, or reshapes them in SQL, keeps only those
// fields in that shape, and plain holds the same fields. path names the
// caller in the mismatch log.
// transcriptOnly says the plaintext row holds no protected field at all, so a
// transcript beside it is the only copy of the body. Decide it from the whole
// row: a read that loads only some fields cannot.
func (s *Store) resolve(ctx context.Context, codec *transcriptcrypto.Codec, rules modeRules, path string, id transcriptcrypto.Identity, plain transcriptcrypto.ProtectedFields, transcriptOnly bool, ciphertext string, view func(*transcriptcrypto.ProtectedFields)) (opening, error) {
	if ciphertext == "" && rules.missingTranscriptError != nil {
		return opening{}, rules.missingTranscriptError
	}
	if ciphertext == "" {
		return opening{fields: plain, outcome: outcomePlaintextFallback}, nil
	}
	msg, err := codec.Decrypt(ctx, id, ciphertext)
	if err != nil {
		return opening{}, safe(err)
	}
	view(&msg)
	// An empty plaintext row beside a sealed transcript is how encrypted mode
	// writes a message, as a writer that already treats the project as
	// encrypted does while this process still uses the mode it read before. Its transcript is
	// the only copy of the body, so it is served, not compared.
	if rules.comparesTranscriptToPlaintext && !transcriptOnly && !s.agrees(ctx, path, id.ProjectID, id.MessageID, msg, plain) {
		return opening{fields: plain, outcome: outcomeStale}, nil
	}
	return opening{fields: msg, outcome: outcomeSuccess}, nil
}

// agrees compares a decrypted transcript with its plaintext row, the same way
// on every read and update path. In shadow mode the plaintext row is the
// source of truth: a transcript that disagrees is logged as an error with each
// differing field's size and nullness, never its contents, and the caller uses
// the plaintext row instead.
func (s *Store) agrees(ctx context.Context, path string, projectID, messageID uuid.UUID, transcript, plain transcriptcrypto.ProtectedFields) bool {
	mismatch := describeMismatch(transcript, plain)
	if len(mismatch) == 0 {
		return true
	}
	s.logger.ErrorContext(ctx, "encrypted transcript disagrees with the plaintext row, using the plaintext row",
		attr.SlogProjectID(projectID.String()), attr.SlogMessageID(messageID.String()),
		attr.SlogTranscriptShadowMismatch(mismatch), attr.SlogReason(path))
	return false
}

// Progress counts messages with a transcript sealed since protected fields updates began
// resealing, not authenticated ciphertext or plaintext removal. Only Load authenticates transcripts. Unattributed rows
// belong to a scoped chat but cannot safely be captured without ownership repair.
type Progress struct{ Current, Waiting, Unattributed int64 }

func (s *Store) Progress(ctx context.Context, organizationID string, projectID uuid.UUID) (Progress, error) {
	if organizationID == "" || projectID == uuid.Nil {
		return Progress{}, ErrInvalid
	}
	row, err := repo.New(s.db).Progress(ctx, repo.ProgressParams{ProjectID: projectID, OrganizationID: organizationID})
	if err != nil {
		return Progress{}, safe(err)
	}
	return Progress{Current: row.Current, Waiting: row.Waiting, Unattributed: row.Unattributed}, nil
}

func sameProtectedFields(a, b transcriptcrypto.ProtectedFields) bool {
	return len(differingFields(a, b)) == 0
}

// SameJSON reports whether two JSON documents hold the same value, ignoring
// formatting and key order, with numbers compared exactly. Both nil is equal;
// nil and non-nil are not. It is how the transcript store compares protected fields, so a
// caller can use it to skip an update that would change nothing.
func SameJSON(a, b []byte) bool { return sameJSON(a, b) }

func sameJSON(a, b []byte) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	decode := func(raw []byte) (any, error) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			return nil, safe(err)
		}
		return v, nil
	}
	x, err := decode(a)
	if err != nil {
		return false
	}
	y, err := decode(b)
	return err == nil && sameValue(x, y)
}
func sameValue(a, b any) bool {
	switch x := a.(type) {
	case json.Number:
		y, ok := b.(json.Number)
		if !ok {
			return false
		}
		p, ok := new(big.Rat).SetString(string(x))
		if !ok {
			return false
		}
		q, ok := new(big.Rat).SetString(string(y))
		return ok && p.Cmp(q) == 0
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !sameValue(x[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, ok := y[k]
			if !ok || !sameValue(v, w) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(a, b)
	}
}
