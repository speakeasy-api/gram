package intentpolicy

import (
	"context"
	"fmt"
	"unicode/utf8"

	"github.com/google/uuid"

	intentpolicyv1 "github.com/speakeasy-api/gram/infra/gen/gram/intentpolicy/v1"
)

const (
	// MaxExportedContentBytes caps the exported text of a carrying message.
	MaxExportedContentBytes = 1 << 20 // 1 MiB

	// MaxExportedArgumentsBytes caps a call's exported arguments. With the
	// message text, one event stays far below the 10 MB Pub/Sub limit.
	MaxExportedArgumentsBytes = 1 << 20 // 1 MiB
)

// Redactor masks secrets in text or JSON before it leaves the server.
type Redactor interface {
	Text(ctx context.Context, text string) (string, bool, error)
}

type maskedText struct {
	text    string
	changed bool
	failed  bool
}

// ContentMasker adds masked call arguments and carrying-message text to
// assessment records. One masker serves one analysis: it scans each carrying
// message once however many of its calls were judged.
type ContentMasker struct {
	redactor Redactor
	messages map[uuid.UUID]MessageRow
	masked   map[uuid.UUID]maskedText
}

// NewContentMasker returns a masker over the analyzed generation's messages.
func NewContentMasker(redactor Redactor, rows []MessageRow) *ContentMasker {
	messages := make(map[uuid.UUID]MessageRow, len(rows))
	for _, row := range rows {
		messages[row.ID] = row
	}
	return &ContentMasker{redactor: redactor, messages: messages, masked: map[uuid.UUID]maskedText{}}
}

// Attach sets r's arguments and carrying message from a. A scan failure
// withholds both rather than exporting unmasked text; only context
// cancellation is returned as an error.
func (m *ContentMasker) Attach(ctx context.Context, r *intentpolicyv1.Assessment, a Assessment) error {
	row := m.messages[a.Action.MessageID]
	message := intentpolicyv1.Assessment_CarryingMessage_builder{
		ContentBytes: new(int64(len(row.Content))),
	}.Build()
	if row.Model != "" {
		message.SetModel(row.Model)
	}
	r.SetMessage(message)

	content, err := m.content(ctx, a.Action.MessageID, row.Content)
	if err != nil {
		return err
	}
	args, err := m.scan(ctx, string(a.Action.Arguments))
	if err != nil {
		return err
	}
	if content.failed || args.failed {
		r.SetWithheld(true)
		r.SetRedacted(false)
		return nil
	}

	text, truncated := truncateUTF8(content.text, MaxExportedContentBytes)
	message.SetContent(text)
	message.SetContentTruncated(truncated)
	argText, argsTruncated := truncateUTF8(args.text, MaxExportedArgumentsBytes)
	r.GetToolCall().SetArguments(argText)
	r.GetToolCall().SetArgumentsTruncated(argsTruncated)
	r.SetWithheld(false)
	r.SetRedacted(content.changed || args.changed)
	return nil
}

func (m *ContentMasker) content(ctx context.Context, id uuid.UUID, text string) (maskedText, error) {
	if cached, ok := m.masked[id]; ok {
		return cached, nil
	}
	masked, err := m.scan(ctx, text)
	if err != nil {
		return maskedText{}, err
	}
	m.masked[id] = masked
	return masked, nil
}

func (m *ContentMasker) scan(ctx context.Context, text string) (maskedText, error) {
	safe, changed, err := m.redactor.Text(ctx, text)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return maskedText{}, fmt.Errorf("mask assessment content: %w", ctxErr)
		}
		return maskedText{text: "", changed: false, failed: true}, nil
	}
	return maskedText{text: safe, changed: changed, failed: false}, nil
}

// truncateUTF8 cuts s to at most limit bytes on a rune boundary.
func truncateUTF8(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	cut := max(limit, 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}
