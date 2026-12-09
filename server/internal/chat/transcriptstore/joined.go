package transcriptstore

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptcrypto"
	"github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/internal/plainrepo"
)

// joinedRow is one message loaded together with its transcript by the same query.
// Every query in internal/plainrepo that reads plaintext body fields LEFT
// JOINs chat_message_transcripts when the project keeps transcripts, so the
// ciphertext arrives in the same round trip as the row. The organization
// lookup that opening needs runs once per project per process, on the first
// transcript read, and is cached after that.
type joinedRow struct {
	body       bodyRefs
	chatID     uuid.UUID
	ciphertext pgtype.Text
	// current reports that the transcript is in the current format: its
	// source_hash is NULL. A legacy transcript carries source_hash, an
	// unkeyed digest of the plaintext. Its writer did not reseal it on every
	// body update, so it may not match the row, and the digest confirms
	// guessed plaintext even after the key is destroyed. Reads therefore
	// serve the plaintext row instead of a legacy transcript, updates reseal
	// it, and HasUnsealedMessages keeps its project out of encrypted mode.
	//
	// Every query in internal/plainrepo already joins only transcripts with
	// source_hash IS NULL and reports transcript_current as
	// ciphertext IS NOT NULL, so today current always equals
	// ciphertext.Valid. It stays so the read path keeps the rule in one
	// place until the column is gone.
	//
	// Remove it with source_hash, in three gated steps:
	//
	//  1. Retire every writer that sets source_hash. No server code in this
	//     version does (SealTranscript clears it; only the test fixtures in
	//     fixtures/queries.sql set it, to stand in for legacy rows), so this
	//     holds once no older binary serves or remains a rollback target.
	//     Then run backfill, which reseals every legacy transcript, until
	//     this returns 0 on prod:
	//
	//	SELECT count(*) FROM chat_message_transcripts WHERE source_hash IS NOT NULL;
	//
	//  2. Deploy code that no longer names the column: drop the
	//     transcript_current columns and the source_hash IS NULL filters
	//     from the queries, the source_hash clause of SealTranscript's
	//     conflict update, this field and its newJoinedRow parameter. In
	//     HasUnsealedMessages drop only the source_hash IS NULL predicate.
	//     Keep its transcript-existence check and both of its callers
	//     (encrypted startup and flag promotion): the count above sees only
	//     transcripts that exist, so it cannot show that every message has
	//     one.
	//  3. Once every serving and rollback-eligible binary runs without the
	//     column, drop it in its own contract migration.
	current bool
	// transcriptBody is what the stored row says about its transcript. The
	// query reads it from the whole row, whether or not it joins the
	// ciphertext, in the same statement and so the same snapshot as the body.
	transcriptBody transcriptBody

	// shape repeats in Go what the query does to a body field in SQL, such as
	// truncating it or blanking it over a size cap, so the opened transcript is
	// served in the same shape and compares equal to the plaintext column.
	shape func(*transcriptcrypto.ProtectedFields)
}

// newJoinedRow is a row whose query serves its body fields as stored. A
// query that reshapes them sets the shape with withShape.
func newJoinedRow(body bodyRefs, chatID uuid.UUID, ciphertext pgtype.Text, current bool, transcriptBody int32) joinedRow {
	return joinedRow{body: body, chatID: chatID, ciphertext: ciphertext, current: current, transcriptBody: transcriptBodyOf(transcriptBody), shape: asIs}
}

// transcriptBody classifies a message by its stored plaintext row and its
// current transcript, as the transcript_body column of a read reports it.
type transcriptBody int32

const (
	// bodyInRow: the row holds a protected field, or there is no current
	// transcript. The row is the source of truth.
	bodyInRow transcriptBody = 0
	// bodyEmptyBesideTranscript: every protected column is empty beside a
	// current transcript, and the metadata measures no content, tool calls
	// or raw content. Encrypted mode writes a message that holds only a
	// storage error, tool outcome notes or tool call summaries this way, and
	// shadow mode seals a genuinely empty message this way too. Only the
	// transcript can tell them apart.
	bodyEmptyBesideTranscript transcriptBody = 1
	// bodyMeasuredInTranscript: as above, and the metadata measures a body,
	// so the body is only in the transcript, as encrypted mode writes it.
	bodyMeasuredInTranscript transcriptBody = 2
)

func transcriptBodyOf(v int32) transcriptBody {
	if v == int32(bodyEmptyBesideTranscript) || v == int32(bodyMeasuredInTranscript) {
		return transcriptBody(v)
	}
	return bodyInRow
}

// transcriptOnly reports whether the transcript is the only copy of whatever
// body the message has, so an opened read serves it instead of comparing it
// with the empty row.
func (b transcriptBody) transcriptOnly() bool { return b != bodyInRow }

// withShape returns the row with the shape its query gives the body fields.
func (r joinedRow) withShape(shape func(*transcriptcrypto.ProtectedFields)) joinedRow {
	r.shape = shape
	return r
}

// asIs leaves the protected fields as they are.
func asIs(*transcriptcrypto.ProtectedFields) {}

// hasTranscript reports whether the row came with a current transcript.
func (r joinedRow) hasTranscript() bool {
	return r.ciphertext.Valid && r.current
}

// currentCiphertext is the row's current transcript, or "" when it has none.
func (r joinedRow) currentCiphertext() string {
	if !r.hasTranscript() {
		return ""
	}
	return r.ciphertext.String
}

// view turns a decrypted transcript into what the row's query loaded: the
// query's shape, and only the fields the row has.
func (r joinedRow) view(m *transcriptcrypto.ProtectedFields) {
	r.shape(m)
	*m = r.body.project(*m)
}

// openChatMessages replaces each row's body with its opened transcript when the
// project keeps transcripts. Store.resolve decides each row, as it does for
// updates; see it for the rules.
//
// reader names the calling read for the plaintext guard, which reports a read
// for a listed project in a process that cannot open transcripts.
func (t *Transcripts) openChatMessages(ctx context.Context, db plainrepo.DBTX, projectID uuid.UUID, reader string, rows []joinedRow) error {
	if len(rows) == 0 {
		return nil
	}
	if err := t.checkOpenable(ctx, projectID, reader); err != nil {
		return err
	}
	if !t.KeepsTranscripts(ctx, projectID) {
		return refuseTranscriptOnly(reader, rows)
	}
	s := t.store
	ctx, span := s.tracer.Start(ctx, "transcriptstore.OpenChatMessages", trace.WithAttributes(
		attr.ProjectID(projectID.String()),
		attr.TranscriptShadowMessageCount(len(rows)),
	))
	defer span.End()

	start := time.Now()
	counts, err := t.openRows(ctx, db, projectID, rows)
	result := classify(err)
	s.metrics.read.recordDuration(ctx, projectID, time.Since(start), result)
	span.SetAttributes(attr.Outcome(result))
	if err != nil {
		s.metrics.read.recordMessages(ctx, projectID, len(rows), result)
		span.RecordError(err)
		span.SetStatus(codes.Error, string(result))
		return fmt.Errorf("open encrypted chat transcript: %w", err)
	}
	for _, o := range []outcome{outcomeSuccess, outcomePlaintextFallback, outcomeStale} {
		s.metrics.read.recordMessages(ctx, projectID, counts[o], o)
	}
	span.SetAttributes(attr.TranscriptShadowPlaintextFallbackCount(counts[outcomePlaintextFallback]))
	return nil
}

// refuseTranscriptOnly fails a read, served from the plaintext columns, that
// loaded a message whose body is only in its transcript. That happens when
// this process does not list a project that writers already keep in
// encrypted mode, as while a configuration change rolls out. Serving the
// empty columns would read as an empty message, so the read fails and the
// caller can retry once the process opens the project's transcripts. The
// query read each row's transcript_body in the same statement as its body,
// so a writer that restores the body in between cannot hide it.
//
// Only a measured body is refused. A row that is empty beside a transcript
// with no measured body is a genuinely empty message sealed in shadow mode
// or, in encrypted mode, one holding only a storage error, tool outcome
// notes or tool call summaries, which have no metadata. Refusing it would
// fail every empty message of a project moved back from shadow to plaintext
// mode, so it is served empty.
func refuseTranscriptOnly(reader string, rows []joinedRow) error {
	if slices.ContainsFunc(rows, func(r joinedRow) bool { return r.transcriptBody == bodyMeasuredInTranscript }) {
		return fmt.Errorf("%s: %w", reader, ErrTranscriptNotOpened)
	}
	return nil
}

// refuseTranscriptOnlyScope fails a text search, matched against the
// plaintext columns, whose scope holds a message with a body only in its
// transcript. The match would drop that message before refuseTranscriptOnly
// could see it, so the search would look complete while missing it. has asks
// whether the scope holds one. A project that keeps transcripts is scanned in
// Go instead and never asks.
func (t *Transcripts) refuseTranscriptOnlyScope(ctx context.Context, db plainrepo.DBTX, projectID uuid.UUID, reader string, has func(context.Context, *plainrepo.Queries) (bool, error)) error {
	if t.KeepsTranscripts(ctx, projectID) {
		return nil
	}
	found, err := has(ctx, plainrepo.New(db))
	if err != nil {
		return fmt.Errorf("%s: find transcript-only messages: %w", reader, err)
	}
	if found {
		return fmt.Errorf("%s: %w", reader, ErrTranscriptNotOpened)
	}
	return nil
}

// isEmptyBody reports whether a row loaded no protected field with a value,
// as encrypted mode leaves every column.
func isEmptyBody(p transcriptcrypto.ProtectedFields) bool {
	return p.Content == "" && len(p.ContentRaw) == 0 && len(p.ToolCalls) == 0 && len(p.ToolCallSummaries) == 0 && p.ToolOutcomeNotes == nil && p.StorageError == nil
}

// openRows resolves every row and writes the opened fields into the rows
// that serve their transcript. It counts the rows by outcome.
func (t *Transcripts) openRows(ctx context.Context, db plainrepo.DBTX, projectID uuid.UUID, rows []joinedRow) (map[outcome]int, error) {
	opener := t.newRowOpener(ctx, db, projectID, rows)
	counts := make(map[outcome]int, 3)
	for _, row := range rows {
		o, err := opener.open(ctx, row)
		if err != nil {
			return nil, err
		}
		counts[o]++
	}
	return counts, nil
}

// openChatMessagesEach opens each row on its own, for a reader that serves
// the rows it can open and reports the others. errs[i] is the error of row
// i. The plaintext guard, which every row shares, is returned as err with
// errs nil. The organization and codec are prepared once, and a failure to
// prepare them fails only the rows that have a transcript. Each opened
// row's outcome is recorded once.
//
// With stopAtFirstError the walk stops at the first row that fails: the
// rows after it are not opened and their errs stay nil, so the caller must
// drop them.
func (t *Transcripts) openChatMessagesEach(ctx context.Context, db plainrepo.DBTX, projectID uuid.UUID, reader string, rows []joinedRow, stopAtFirstError bool) ([]error, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	if err := t.checkOpenable(ctx, projectID, reader); err != nil {
		return nil, err
	}
	errs := make([]error, len(rows))
	if !t.KeepsTranscripts(ctx, projectID) {
		for i := range rows {
			errs[i] = refuseTranscriptOnly(reader, rows[i:i+1])
		}
		return errs, nil
	}
	s := t.store
	ctx, span := s.tracer.Start(ctx, "transcriptstore.OpenChatMessages", trace.WithAttributes(
		attr.ProjectID(projectID.String()),
		attr.TranscriptShadowMessageCount(len(rows)),
	))
	defer span.End()

	start := time.Now()
	opener := t.newRowOpener(ctx, db, projectID, rows)
	counts := make(map[outcome]int, 3)
	for i, row := range rows {
		o, err := opener.open(ctx, row)
		if err != nil {
			errs[i] = fmt.Errorf("open encrypted chat transcript: %w", err)
			counts[classify(err)]++
			if stopAtFirstError {
				break
			}
			continue
		}
		counts[o]++
	}
	failed := cmp.Or(errs...)
	result := classify(failed)
	s.metrics.read.recordDuration(ctx, projectID, time.Since(start), result)
	span.SetAttributes(attr.Outcome(result))
	if failed != nil {
		span.RecordError(failed)
		span.SetStatus(codes.Error, string(result))
	}
	for o, n := range counts {
		s.metrics.read.recordMessages(ctx, projectID, n, o)
	}
	span.SetAttributes(attr.TranscriptShadowPlaintextFallbackCount(counts[outcomePlaintextFallback]))
	return errs, nil
}

// rowOpener holds what opening a project's rows needs, prepared once per read.
type rowOpener struct {
	store     *Store
	projectID uuid.UUID
	rules     modeRules
	// codec opens the rows that have a transcript. It is nil when no row has
	// one, so the organization lookup is skipped, or when preparing it
	// failed with setupErr.
	codec    *transcriptcrypto.Codec
	setupErr error
}

func (t *Transcripts) newRowOpener(ctx context.Context, db plainrepo.DBTX, projectID uuid.UUID, rows []joinedRow) *rowOpener {
	opener := &rowOpener{store: t.store, projectID: projectID, rules: t.Mode(ctx, projectID).rules(), codec: nil, setupErr: nil}
	if !slices.ContainsFunc(rows, joinedRow.hasTranscript) {
		return opener
	}
	organizationID, err := t.organization(ctx, db, projectID)
	if err != nil {
		opener.setupErr = err
		return opener
	}
	codec, err := transcriptcrypto.New(t.store.service, organizationID)
	if err != nil {
		opener.setupErr = safe(err)
		return opener
	}
	opener.codec = codec
	return opener
}

// open resolves one row and writes the opened fields into it when it serves
// its transcript. A row without a transcript needs no codec: Store.resolve
// serves its plaintext or fails it as the mode requires.
func (o *rowOpener) open(ctx context.Context, row joinedRow) (outcome, error) {
	if row.hasTranscript() && o.setupErr != nil {
		return outcomeError, o.setupErr
	}
	id := transcriptcrypto.Identity{ProjectID: o.projectID, ChatID: row.chatID, MessageID: row.body.MessageID}
	opened, err := o.store.resolve(ctx, o.codec, o.rules, "read", id, row.body.plain(), row.transcriptBody.transcriptOnly(), row.currentCiphertext(), row.view)
	if err != nil {
		return outcomeError, err
	}
	if opened.outcome == outcomeSuccess {
		row.body.set(opened.fields)
	}
	return opened.outcome, nil
}

// organization resolves a listed project's organization once per process.
func (t *Transcripts) organization(ctx context.Context, db plainrepo.DBTX, projectID uuid.UUID) (string, error) {
	if cached, ok := t.organizations.Load(projectID); ok {
		if org, ok := cached.(string); ok {
			return org, nil
		}
	}
	org, err := plainrepo.New(db).GetProjectOrganizationID(ctx, projectID)
	if err != nil {
		return "", safe(err)
	}
	if org == "" {
		return "", ErrInvalid
	}
	t.organizations.Store(projectID, org)
	return org, nil
}

// bodyRefs is the protected fields one loaded row has, so an opened transcript
// can replace them whatever query loaded the row. A field the row did not
// load is not in fields and is left alone.
type bodyRefs struct {
	MessageID uuid.UUID
	fields    []bodyField
}

// bodyOf lists the fields a row loaded.
func bodyOf(messageID uuid.UUID, fields ...bodyField) bodyRefs {
	return bodyRefs{MessageID: messageID, fields: fields}
}

// set writes the opened fields into the row.
func (b bodyRefs) set(f transcriptcrypto.ProtectedFields) {
	for _, field := range b.fields {
		field.store(f)
	}
}

// plain is the row's loaded fields, with every other field zero.
func (b bodyRefs) plain() transcriptcrypto.ProtectedFields {
	var p transcriptcrypto.ProtectedFields
	for _, field := range b.fields {
		field.load(&p)
	}
	return p
}

// project keeps the fields the row loaded and zeroes the rest, so it
// compares with plain on the loaded fields only.
func (b bodyRefs) project(m transcriptcrypto.ProtectedFields) transcriptcrypto.ProtectedFields {
	var p transcriptcrypto.ProtectedFields
	for _, field := range b.fields {
		field.copy(&p, m)
	}
	return p
}

// bodyField is one protected field of a loaded row.
type bodyField struct {
	// load copies the row's value into the protected fields.
	load func(*transcriptcrypto.ProtectedFields)
	// store writes the protected fields' value into the row.
	store func(transcriptcrypto.ProtectedFields)
	// copy copies the field from src to dst.
	copy func(dst *transcriptcrypto.ProtectedFields, src transcriptcrypto.ProtectedFields)
}

func contentField(v *string) bodyField {
	return bodyField{
		load:  func(p *transcriptcrypto.ProtectedFields) { p.Content = *v },
		store: func(f transcriptcrypto.ProtectedFields) { *v = f.Content },
		copy: func(dst *transcriptcrypto.ProtectedFields, src transcriptcrypto.ProtectedFields) {
			dst.Content = src.Content
		},
	}
}

func contentRawField(v *[]byte) bodyField {
	return bodyField{
		load:  func(p *transcriptcrypto.ProtectedFields) { p.ContentRaw = *v },
		store: func(f transcriptcrypto.ProtectedFields) { *v = f.ContentRaw },
		copy: func(dst *transcriptcrypto.ProtectedFields, src transcriptcrypto.ProtectedFields) {
			dst.ContentRaw = src.ContentRaw
		},
	}
}

func toolCallsField(v *[]byte) bodyField {
	return bodyField{
		load:  func(p *transcriptcrypto.ProtectedFields) { p.ToolCalls = *v },
		store: func(f transcriptcrypto.ProtectedFields) { *v = f.ToolCalls },
		copy: func(dst *transcriptcrypto.ProtectedFields, src transcriptcrypto.ProtectedFields) {
			dst.ToolCalls = src.ToolCalls
		},
	}
}

func toolOutcomeNotesField(v *pgtype.Text) bodyField {
	return bodyField{
		load:  func(p *transcriptcrypto.ProtectedFields) { p.ToolOutcomeNotes = textPointer(*v) },
		store: func(f transcriptcrypto.ProtectedFields) { *v = optionalText(f.ToolOutcomeNotes) },
		copy: func(dst *transcriptcrypto.ProtectedFields, src transcriptcrypto.ProtectedFields) {
			dst.ToolOutcomeNotes = src.ToolOutcomeNotes
		},
	}
}

func toolCallSummariesField(v *[]byte) bodyField {
	return bodyField{
		load:  func(p *transcriptcrypto.ProtectedFields) { p.ToolCallSummaries = *v },
		store: func(f transcriptcrypto.ProtectedFields) { *v = f.ToolCallSummaries },
		copy: func(dst *transcriptcrypto.ProtectedFields, src transcriptcrypto.ProtectedFields) {
			dst.ToolCallSummaries = src.ToolCallSummaries
		},
	}
}

func storageErrorField(v *pgtype.Text) bodyField {
	return bodyField{
		load:  func(p *transcriptcrypto.ProtectedFields) { p.StorageError = textPointer(*v) },
		store: func(f transcriptcrypto.ProtectedFields) { *v = optionalText(f.StorageError) },
		copy: func(dst *transcriptcrypto.ProtectedFields, src transcriptcrypto.ProtectedFields) {
			dst.StorageError = src.StorageError
		},
	}
}

func textPointer(v pgtype.Text) *string {
	if !v.Valid {
		return nil
	}
	return &v.String
}
