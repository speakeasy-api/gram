// Package messagebodies seals and opens Channels message bodies under the
// owning organization's key, the channels-messages use case of package
// orgencryption.
//
// Every message written through Bodies stores only the sealed body. Messages
// written before bodies were sealed keep their plaintext in
// channels_messages.body, and readers serve it as it is. The use case has no
// platform-key copies and no transitions: an organization's first sealed
// message creates its key.
//
// A sealed body is bound to its organization and column as associated data,
// and to its project, conversation and message ids inside the payload, so a
// body copied onto another row does not open.
package messagebodies

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/speakeasy-api/gram/server/internal/orgencryption"
	orgrepo "github.com/speakeasy-api/gram/server/internal/orgencryption/repo"
)

// Column is the "table.column" name bound into every sealed body. It must
// never change, or stored bodies stop opening.
const Column = "channels_messages.body_org_encrypted"

// payloadVersion identifies the sealed payload layout.
const payloadVersion = 1

// ErrMismatchedIdentity means a sealed body opened but belongs to another
// message, so it was copied onto this row.
var ErrMismatchedIdentity = errors.New("messagebodies: sealed body belongs to another message")

// provisionTimeout bounds a shared key creation, which outlives any one
// caller's cancellation. Creating a key is a handful of KMS and database calls.
const provisionTimeout = time.Minute

// ErrEmptyBody means a body is empty. A message always has text, so an empty
// body is never sealed, and a sealed one that opens empty is refused.
var ErrEmptyBody = errors.New("messagebodies: message body is empty")

// Identity is the row a body is sealed for.
type Identity struct {
	// ProjectID is the message's project.
	ProjectID uuid.UUID `json:"project_id"`

	// ConversationID is the conversation the message was posted to.
	ConversationID uuid.UUID `json:"conversation_id"`

	// MessageID is the channels_messages row id.
	MessageID uuid.UUID `json:"message_id"`
}

type payload struct {
	Version int `json:"version"`
	Identity
	Body string `json:"body"`
}

// Provisioner makes sure an organization has its key and a data key for a
// use case. *orgencryption.Provisioner implements it.
type Provisioner interface {
	EnsureUseCase(ctx context.Context, organizationID string, useCase orgencryption.UseCase, actor orgencryption.Actor) error
}

// Bodies seals and opens message bodies. A nil *Bodies is a process without
// organization encryption: every call fails with
// orgencryption.ErrOrganizationEncryptionUnavailable.
type Bodies struct {
	service     *orgencryption.Service
	provisioner Provisioner

	// provisioning shares one in-flight key creation per organization, so a
	// burst of first posts in this process mints one KMS key rather than one
	// per caller.
	provisioning *singleflight.Group
}

// New builds Bodies over the process's organization encryption. provisioner
// may be nil in a process that only reads; Prepare then fails for an
// organization without a key.
func New(service *orgencryption.Service, provisioner Provisioner) *Bodies {
	if service == nil {
		return nil
	}

	return &Bodies{service: service, provisioner: provisioner, provisioning: &singleflight.Group{}}
}

// Prepare loads the organization's active data key into the process cache,
// creating the key on the organization's first use. Call it outside any
// transaction: it may call KMS. Seal never does.
func (b *Bodies) Prepare(ctx context.Context, organizationID string) error {
	if b == nil {
		return orgencryption.ErrOrganizationEncryptionUnavailable
	}

	err := b.service.Warm(ctx, organizationID, orgencryption.UseCaseChannelsMessages)
	if errors.Is(err, orgencryption.ErrNotProvisioned) && b.provisioner != nil {
		flight := b.provisioning.DoChan(organizationID, func() (any, error) {
			// Callers still waiting get the result even when the one that
			// started it gives up; provisionTimeout bounds it.
			shared, cancel := context.WithTimeout(context.WithoutCancel(ctx), provisionTimeout)
			defer cancel()
			return nil, b.provisioner.EnsureUseCase(shared, organizationID, orgencryption.UseCaseChannelsMessages, orgencryption.SystemActor())
		})
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for channels message key: %w", ctx.Err())
		case result := <-flight:
			if result.Err != nil {
				return fmt.Errorf("provision channels message key: %w", result.Err)
			}
		}
		err = b.service.Warm(ctx, organizationID, orgencryption.UseCaseChannelsMessages)
	}
	if err != nil {
		return fmt.Errorf("load channels message key: %w", err)
	}

	return nil
}

// Seal encrypts body for the message identity names. It reads key
// configuration through tx and never calls KMS. When the active data key is
// not cached it fails with orgencryption.ErrKeyNotWarm, or
// orgencryption.ErrNotProvisioned before the organization's first key: end
// the transaction, run Prepare and try again.
func (b *Bodies) Seal(ctx context.Context, tx orgrepo.DBTX, organizationID string, identity Identity, body string) (string, error) {
	if b == nil {
		return "", orgencryption.ErrOrganizationEncryptionUnavailable
	}
	if err := identity.validate(); err != nil {
		return "", err
	}
	if body == "" {
		return "", ErrEmptyBody
	}

	encryptor, err := b.service.ForIn(tx, organizationID, orgencryption.UseCaseChannelsMessages)
	if err != nil {
		return "", fmt.Errorf("scope channels message encryption: %w", err)
	}

	plaintext, err := json.Marshal(payload{Version: payloadVersion, Identity: identity, Body: body})
	if err != nil {
		return "", fmt.Errorf("encode channels message body: %w", err)
	}

	sealed, err := encryptor.Encrypt(ctx, Column, plaintext)
	if err != nil {
		return "", fmt.Errorf("seal channels message body: %w", err)
	}

	return sealed, nil
}

// Open decrypts a sealed body through the pool. Call it outside any
// transaction: it may call KMS.
func (b *Bodies) Open(ctx context.Context, organizationID string, identity Identity, sealed string) (string, error) {
	if b == nil {
		return "", orgencryption.ErrOrganizationEncryptionUnavailable
	}

	encryptor, err := b.service.For(organizationID, orgencryption.UseCaseChannelsMessages)
	if err != nil {
		return "", fmt.Errorf("scope channels message decryption: %w", err)
	}

	return open(ctx, encryptor, identity, sealed)
}

func open(ctx context.Context, encryptor *orgencryption.Encryptor, identity Identity, sealed string) (string, error) {
	plaintext, err := encryptor.Decrypt(ctx, Column, sealed)
	if err != nil {
		return "", fmt.Errorf("open channels message body: %w", err)
	}

	var decoded payload
	if err := json.Unmarshal(plaintext, &decoded); err != nil {
		return "", fmt.Errorf("decode channels message body: %w", err)
	}
	if decoded.Version != payloadVersion {
		return "", fmt.Errorf("decode channels message body: unsupported version %d", decoded.Version)
	}
	if decoded.Identity != identity {
		return "", ErrMismatchedIdentity
	}
	if decoded.Body == "" {
		return "", ErrEmptyBody
	}

	return decoded.Body, nil
}

func (i Identity) validate() error {
	if i.ProjectID == uuid.Nil || i.ConversationID == uuid.Nil || i.MessageID == uuid.Nil {
		return errors.New("messagebodies: project, conversation and message ids are required")
	}

	return nil
}
