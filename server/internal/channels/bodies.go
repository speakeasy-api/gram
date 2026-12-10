package channels

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/channels/messagebodies"
	"github.com/speakeasy-api/gram/server/internal/orgencryption"
)

// messageCarrier is an operation result that holds message views. Their
// bodies are opened after the operation's transaction ends, so a KMS call
// never runs while it holds a connection. The views are reached through
// pointers into the result's own slices and maps, so opening them changes the
// result the caller returns.
type messageCarrier interface {
	messageViews() []*messageView
}

func (v readView) messageViews() []*messageView { return viewPointers(v.Messages) }

func (v historyView) messageViews() []*messageView { return viewPointers(v.Messages) }

func (v conversationsView) messageViews() []*messageView { return lastMessages(v.Threads) }

func (v snapshotView) messageViews() []*messageView {
	return append(viewPointers(v.Messages), lastMessages(v.Threads)...)
}

func (v *messageView) messageViews() []*messageView { return []*messageView{v} }

// threadsResource is the channels://threads resource: conversations and their
// last-message previews.
type threadsResource map[string]threadView

func (t threadsResource) messageViews() []*messageView { return lastMessages(t) }

func viewPointers(views []messageView) []*messageView {
	out := make([]*messageView, 0, len(views))
	for i := range views {
		out = append(out, &views[i])
	}
	return out
}

func lastMessages(threads map[string]threadView) []*messageView {
	out := make([]*messageView, 0, len(threads))
	for _, thread := range threads {
		if thread.LastMessage != nil {
			out = append(out, thread.LastMessage)
		}
	}
	return out
}

// snapshotAfterWrite are the operations that may commit a change and then
// return a snapshot. When the snapshot's bodies do not open, the error says
// the change was saved, so the caller does not mistake it for a failed write.
var snapshotAfterWrite = map[string]bool{
	"channels_admin":    true,
	"channels_presence": true,
}

// errMissingBody means a stored message has neither a sealed nor a plaintext
// body.
var errMissingBody = errors.New("channels message has no stored body")

// errMessageKeyCold means a post found the organization's message key not
// loaded, or not yet created. operate loads it outside the transaction and
// runs the post again.
var errMessageKeyCold = fmt.Errorf("%w: message key is not loaded", ErrUnavailable)

// storedBody is a message body as it is stored. A message posted before bodies
// were sealed has plaintext; any other has a body sealed for identity.
type storedBody struct {
	plaintext pgtype.Text
	sealed    pgtype.Text
	identity  messagebodies.Identity
}

// replayedPost is the message a retried post's idempotency key already names.
// Its body is opened and compared with the retry's text after the transaction
// ends, because opening it may call KMS.
type replayedPost struct {
	message messageView
	text    string
}

// openResult opens the message bodies result carries. Call it only after the
// operation's transaction has ended, so a KMS call never runs while it holds a
// connection. A body that does not open fails the whole result rather than
// serving a message without its text.
func (h *Handler) openResult(ctx context.Context, organizationID, op string, result any) (any, error) {
	if replay, ok := result.(*replayedPost); ok {
		message, err := h.confirmReplay(ctx, organizationID, replay)
		if err != nil {
			return nil, err
		}
		return message, nil
	}
	carrier, ok := result.(messageCarrier)
	if !ok {
		return result, nil
	}
	for _, view := range carrier.messageViews() {
		if err := h.openView(ctx, organizationID, view); err != nil {
			if snapshotAfterWrite[op] {
				return nil, fmt.Errorf("%w; any change this request made was saved, but its snapshot could not be loaded", err)
			}
			return nil, err
		}
	}
	return result, nil
}

// confirmReplay returns the replayed message when it carries the retry's text,
// and an idempotency key conflict when it does not.
func (h *Handler) confirmReplay(ctx context.Context, organizationID string, replay *replayedPost) (*messageView, error) {
	message := replay.message
	if err := h.openView(ctx, organizationID, &message); err != nil {
		return nil, err
	}
	if message.Text != replay.text {
		return nil, fmt.Errorf("%w: idempotency key conflict", ErrInvalid)
	}
	return &message, nil
}

// openView sets the text of view from its stored body. A sealed body is
// opened under the organization's key, and a plaintext body is served as it
// is. A sealed body that does not open, or a message with neither, is an
// error.
func (h *Handler) openView(ctx context.Context, organizationID string, view *messageView) error {
	if view.stored == nil {
		return nil
	}
	stored := *view.stored
	switch {
	case stored.sealed.Valid:
		body, err := h.bodies.Open(ctx, organizationID, stored.identity, stored.sealed.String)
		if err != nil {
			return h.bodyError(ctx, organizationID, "open channels message body", err)
		}
		view.Text = body
	case stored.plaintext.Valid:
		view.Text = stored.plaintext.String
	default:
		return h.bodyError(ctx, organizationID, "open channels message body", errMissingBody)
	}
	view.stored = nil
	return nil
}

// prepareBodies loads the organization's message key, creating it on the
// organization's first post. Call it outside any transaction: it may call
// KMS.
func (h *Handler) prepareBodies(ctx context.Context, organizationID string) error {
	if err := h.bodies.Prepare(ctx, organizationID); err != nil {
		return h.bodyError(ctx, organizationID, "prepare channels message key", err)
	}
	return nil
}

// sealBody seals a new message body inside the posting transaction. It fails
// with errMessageKeyCold when the key is not loaded.
func (h *Handler) sealBody(ctx context.Context, tx pgx.Tx, organizationID string, identity messagebodies.Identity, body string) (string, error) {
	sealed, err := h.bodies.Seal(ctx, tx, organizationID, identity, body)
	switch {
	case errors.Is(err, orgencryption.ErrKeyNotWarm), errors.Is(err, orgencryption.ErrNotProvisioned):
		return "", errMessageKeyCold
	case err != nil:
		return "", h.bodyError(ctx, organizationID, "seal channels message body", err)
	}
	return sealed, nil
}

// bodyError logs a failure to seal or open a body and returns it as
// ErrUnavailable. The caller sees no key or ciphertext detail.
func (h *Handler) bodyError(ctx context.Context, organizationID, operation string, err error) error {
	h.logger.ErrorContext(ctx, operation, attr.SlogOrganizationID(organizationID), attr.SlogError(err))
	if errors.Is(err, orgencryption.ErrSuspended) || errors.Is(err, orgencryption.ErrInvalidKey) {
		return fmt.Errorf("%w: this organization's encryption key is suspended or invalid", ErrUnavailable)
	}
	return fmt.Errorf("%w: message encryption is unavailable", ErrUnavailable)
}
