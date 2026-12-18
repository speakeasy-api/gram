package activities

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/email"
	"github.com/speakeasy-api/gram/server/internal/keys"
	keysrepo "github.com/speakeasy-api/gram/server/internal/keys/repo"
	"github.com/speakeasy-api/gram/server/internal/orghost"
)

// maxFoundURLChars bounds the location shown in the email.
const maxFoundURLChars = 500

// LeakedAPIKeyEmails tells an organization that one of its keys was revoked
// because a secret scanner found it in public.
type LeakedAPIKeyEmails struct {
	logger   *slog.Logger
	db       *pgxpool.Pool
	emails   *email.Service
	orgHosts *orghost.Resolver
}

func NewLeakedAPIKeyEmails(logger *slog.Logger, db *pgxpool.Pool, emails *email.Service, orgHosts *orghost.Resolver) *LeakedAPIKeyEmails {
	return &LeakedAPIKeyEmails{
		logger:   logger.With(attr.SlogComponent("leaked-api-key-emails")),
		db:       db,
		emails:   emails,
		orgHosts: orgHosts,
	}
}

// Send emails the organization's admins and the key's creator, once each.
// Recipients that were sent to are not sent to again on a retry: each send
// is keyed on the recipient and the key. Errors are returned joined, so the
// workflow retries the recipients that failed.
func (l *LeakedAPIKeyEmails) Send(ctx context.Context, input keys.LeakedAPIKeyEmail) error {
	keyID, err := uuid.Parse(input.KeyID)
	if err != nil {
		return fmt.Errorf("parse key id: %w", err)
	}
	details, err := keysrepo.New(l.db).GetLeakedAPIKeyEmailDetails(ctx, keysrepo.GetLeakedAPIKeyEmailDetailsParams{
		ID:             keyID,
		OrganizationID: input.OrganizationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		l.logger.WarnContext(ctx, "leaked api key to email about no longer exists",
			attr.SlogAPIKeyID(input.KeyID), attr.SlogOrganizationID(input.OrganizationID))
		return nil
	}
	if err != nil {
		return fmt.Errorf("get leaked api key email details: %w", err)
	}

	apiKeysURL := ""
	if siteURL := l.orgHosts.SiteURL(details.DefaultHost); siteURL != nil {
		apiKeysURL = siteURL.JoinPath(details.OrganizationSlug, "api-keys").String()
	}
	tmpl := email.LeakedAPIKeyRevoked{
		OrganizationName: conv.Default(details.OrganizationName, "your organization"),
		KeyName:          details.Name,
		KeyPrefix:        details.KeyPrefix,
		FoundURL:         conv.Default(conv.TruncateString(input.FoundURL, maxFoundURLChars), "a public place GitHub did not name"),
		APIKeysURL:       apiKeysURL,
	}

	admins, resolveErr := authz.ResolveOrganizationAdminEmails(ctx, l.db, input.OrganizationID)
	recipients := leakedAPIKeyEmailRecipients(admins, details.CreatorEmail)
	var errs []error
	if resolveErr != nil {
		errs = append(errs, fmt.Errorf("resolve organization admins: %w", resolveErr))
	}
	sent := 0
	for _, recipient := range recipients {
		idempotencyKey := email.RecipientIdempotencyKey(recipient, "leaked-api-key-revoked", keyID.String())
		if err := l.emails.SendIdempotentForOrganization(ctx, input.OrganizationID, recipient, idempotencyKey, tmpl); err != nil {
			if errors.Is(err, email.ErrSuppressed) {
				continue
			}
			errs = append(errs, fmt.Errorf("send leaked api key email: %w", err))
			continue
		}
		sent++
	}
	if len(recipients) == 0 && resolveErr == nil {
		l.logger.WarnContext(ctx, "no one to email about a leaked api key",
			attr.SlogAPIKeyID(input.KeyID), attr.SlogOrganizationID(input.OrganizationID))
	}
	l.logger.InfoContext(ctx, "emailed about a leaked api key",
		attr.SlogAPIKeyID(input.KeyID),
		attr.SlogOrganizationID(input.OrganizationID),
		attr.SlogSecretScanningEmailRecipientCount(sent),
	)
	return errors.Join(errs...)
}

// leakedAPIKeyEmailRecipients is the admins plus the creator, each address
// once, compared case-insensitively.
func leakedAPIKeyEmailRecipients(admins []string, creator string) []string {
	seen := make(map[string]struct{}, len(admins)+1)
	out := make([]string, 0, len(admins)+1)
	for _, recipient := range append(append([]string(nil), admins...), creator) {
		normalized := conv.NormalizeEmail(recipient)
		if normalized == "" {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}
		out = append(out, recipient)
	}
	return out
}
