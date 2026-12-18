package transcriptstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/metric"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

// ErrPlaintextRead means a read for a project that keeps encrypted transcripts
// would have served plaintext, because this process cannot open transcripts.
var ErrPlaintextRead = errors.New("plaintext chat transcript read for a project that keeps encrypted transcripts")

// ErrTranscriptNotOpened means a read or update loaded a message whose body
// is only in its encrypted transcript, for a project this process does not
// open transcripts for. It can succeed once this process reads the project's
// new mode.
var ErrTranscriptNotOpened = errors.New("chat message body is only in an encrypted transcript this process does not open")

// meterPlaintextReads counts reads, by reader, that served or would have
// served plaintext for a project that keeps encrypted transcripts. It is not
// the plaintext_fallback outcome of shadow reads, which is legal: that counts
// messages that have no transcript yet.
const meterPlaintextReads = "chat.transcript_shadow.plaintext_reads"

// outcomeUnopened is a read for a project in a transcript mode by a process
// with no store.
const outcomeUnopened outcome = "unopened"

// plaintextGuard reports reads that bypass the transcripts of a project in a
// transcript mode.
type plaintextGuard struct {
	logger *slog.Logger
	reads  metric.Int64Counter

	// strict fails a shadow-mode read instead of serving plaintext. Tests and
	// local development run strict; production logs, counts and serves, so an
	// alert fires without breaking the request. An encrypted-mode read always
	// fails: its plaintext columns are empty, so there is nothing to serve.
	strict bool
}

// NewReadOnlyTranscripts is for a process that reads chat messages without
// the transcript store. It knows which projects keep transcripts but cannot
// open them: every read for one of them goes through
// the plaintext guard; see WithPlaintextGuard.
func NewReadOnlyTranscripts() *Transcripts {
	return NewTranscripts(nil)
}

// WithPlaintextGuard reports a read for a project in a transcript mode that
// this process cannot open: an error log, a count of meterPlaintextReads and, when strict
// or for an encrypted-mode project, a failed read. Without a guard every such
// read fails.
func (t *Transcripts) WithPlaintextGuard(logger *slog.Logger, meterProvider metric.MeterProvider, strict bool) (*Transcripts, error) {
	reads, err := meterProvider.Meter(instrumentationName).Int64Counter(
		meterPlaintextReads,
		metric.WithDescription("Chat transcript reads that served or would have served plaintext for a project that keeps encrypted transcripts"),
		metric.WithUnit("{read}"),
	)
	if err != nil {
		return nil, fmt.Errorf("create %s: %w", meterPlaintextReads, err)
	}
	t.logger = logger
	t.guard = &plaintextGuard{logger: logger, reads: reads, strict: strict}
	return t, nil
}

// inTranscriptMode reports whether the project keeps transcripts, whether or
// not this process can open them, and whether its columns may be empty, as they
// are in encrypted mode and may be when the mode is unknown.
func (t *Transcripts) inTranscriptMode(ctx context.Context, db DBTX, projectID uuid.UUID) (keeps bool, emptyColumns bool) {
	mode := t.knownMode(ctx, db, projectID)
	return mode != ModePlaintext, mode == ModeEncrypted || mode == ModeUnknown
}

// checkOpenable lets a read through unless the project keeps transcripts and
// this process has no store to open them.
func (t *Transcripts) checkOpenable(ctx context.Context, db DBTX, projectID uuid.UUID, reader string) error {
	if t == nil || t.store != nil {
		return nil
	}
	keeps, emptyColumns := t.inTranscriptMode(ctx, db, projectID)
	if !keeps {
		return nil
	}
	if t.guard == nil {
		return fmt.Errorf("%s: %w", reader, ErrPlaintextRead)
	}
	t.guard.reads.Add(ctx, 1, metric.WithAttributes(
		attr.ProjectID(projectID.String()),
		attr.TranscriptShadowReader(reader),
		attr.Outcome(string(outcomeUnopened)),
	))
	t.guard.logger.ErrorContext(ctx, "plaintext chat transcript read for a project that keeps encrypted transcripts",
		attr.SlogProjectID(projectID.String()),
		attr.SlogTranscriptShadowReader(reader),
		attr.SlogOutcome(string(outcomeUnopened)),
	)
	if t.guard.strict || emptyColumns {
		return fmt.Errorf("%s: %w", reader, ErrPlaintextRead)
	}
	return nil
}
