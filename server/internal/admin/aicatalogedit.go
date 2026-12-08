package admin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	gen "github.com/speakeasy-api/gram/server/gen/admin"
	"github.com/speakeasy-api/gram/server/internal/admin/repo"
	"github.com/speakeasy-api/gram/server/internal/agent/aitargets"
	"github.com/speakeasy-api/gram/server/internal/aivendors"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oauthwire"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

// maxConfigDirLength bounds one config folder; nothing else bounds it.
const maxConfigDirLength = 256

// aiProductDefinition is a validated set of the fields staff edit on a product.
type aiProductDefinition struct {
	displayName     string
	category        pgtype.Text
	bundleIDs       []string
	binaries        []string
	configDirs      []string
	processNames    []string
	versionPlistKey pgtype.Text
	clientInfoNames []string
}

func newAIProductDefinition(displayName string, category *string, bundleIDs, binaries, configDirs, processNames []string, versionPlistKey *string, clientInfoNames []string) (aiProductDefinition, error) {
	var def aiProductDefinition
	name, err := catalogDisplayName("Name", displayName)
	if err != nil {
		return def, err
	}
	def.displayName = name
	if category != nil {
		if !slices.Contains(aitargets.KnownCategories(), aitargets.Category(*category)) {
			return def, oops.E(oops.CodeBadRequest, nil, "Category must be harness, assistant or local_model.")
		}
		def.category = conv.ToPGText(*category)
	}

	lists := []struct {
		label  string
		values []string
		max    int
		out    *[]string
	}{
		{label: "macOS app bundle ID", values: bundleIDs, max: 0, out: &def.bundleIDs},
		{label: "Binary name", values: binaries, max: 0, out: &def.binaries},
		{label: "Config directory", values: configDirs, max: maxConfigDirLength, out: &def.configDirs},
		{label: "Process name", values: processNames, max: 0, out: &def.processNames},
		{label: "Reported name", values: clientInfoNames, max: aitargets.MaxClientInfoNameLength, out: &def.clientInfoNames},
	}
	for _, list := range lists {
		cleaned, err := catalogList(list.label, list.values, list.max)
		if err != nil {
			return def, err
		}
		*list.out = cleaned
	}

	scanned := len(def.bundleIDs)+len(def.binaries)+len(def.configDirs)+len(def.processNames) > 0
	if scanned && !def.category.Valid {
		return def, oops.E(oops.CodeBadRequest, nil, "Choose a category. An AI product with device signatures needs one.")
	}
	if versionPlistKey != nil {
		if !validCatalogText(*versionPlistKey) {
			return def, oops.E(oops.CodeBadRequest, nil, "Version plist key must be valid UTF-8 without NUL.")
		}
		if key := strings.TrimSpace(*versionPlistKey); key != "" {
			if !scanned {
				return def, oops.E(oops.CodeBadRequest, nil, "Version plist key only applies to an AI product with device signatures.")
			}
			def.versionPlistKey = conv.ToPGText(key)
		}
	}
	return def, nil
}

func catalogDisplayName(label, value string) (string, error) {
	if !validCatalogText(value) {
		return "", oops.E(oops.CodeBadRequest, nil, "%s must be valid UTF-8 without NUL.", label)
	}
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || utf8.RuneCountInString(trimmed) > aitargets.MaxDisplayNameLength {
		return "", oops.E(oops.CodeBadRequest, nil, "%s must be 1 to %d characters.", label, aitargets.MaxDisplayNameLength)
	}
	return trimmed, nil
}

// catalogList trims each entry and refuses blanks and repeats; maxRunes of zero
// leaves length to the scan target validator.
func catalogList(label string, values []string, maxRunes int) ([]string, error) {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !validCatalogText(value) {
			return nil, oops.E(oops.CodeBadRequest, nil, "%s must be valid UTF-8 without NUL.", label)
		}
		trimmed := strings.TrimSpace(value)
		switch {
		case trimmed == "":
			return nil, oops.E(oops.CodeBadRequest, nil, "%s can't be blank.", label)
		case maxRunes > 0 && utf8.RuneCountInString(trimmed) > maxRunes:
			return nil, oops.E(oops.CodeBadRequest, nil, "%s %q is longer than %d characters.", label, trimmed, maxRunes)
		case slices.Contains(out, trimmed):
			return nil, oops.E(oops.CodeBadRequest, nil, "%s %q is listed twice.", label, trimmed)
		}
		out = append(out, trimmed)
	}
	return out, nil
}

// catalogWrite is what one staff write did.
type catalogWrite struct {
	// productID is the product the response shows.
	productID string
	// definition is whether the write set the product's own fields, which
	// then have to pass the product rules.
	definition bool
	// changed is false when the write found nothing to change.
	changed bool
	// removal marks a product delete. It skips the organization guards on
	// what devices newly get; a sibling that newly owns a shared vendor key
	// is the only thing it can add.
	removal bool
}

func (s *Service) CreateAIProduct(ctx context.Context, p *gen.CreateAIProductPayload) (*gen.AdminAIProduct, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if !validCatalogText(p.ID) || !aitargets.ValidID(p.ID) {
		return nil, oops.E(oops.CodeBadRequest, nil, "ID must be 1 to 64 lowercase letters, digits or hyphens, and start with a letter or digit.")
	}
	if !validCatalogText(p.VendorKey) || !aitargets.ValidVendorKey(p.VendorKey) {
		return nil, oops.E(oops.CodeBadRequest, nil, "Vendor key must be 1 to 64 lowercase letters, digits or hyphens, and start with a letter or digit.")
	}
	// Aliases and families are keyed on built-in ids, and the startup seed
	// adds built-in products itself.
	if _, builtIn := aivendors.CompiledSnapshot().LiveProduct(p.ID); builtIn {
		return nil, oops.E(oops.CodeConflict, nil, "%q is the ID of an AI product in the built-in list. Choose another ID.", p.ID)
	}
	def, err := newAIProductDefinition(p.DisplayName, p.Category, p.BundleIds, p.Binaries, p.ConfigDirs, p.ProcessNames, p.VersionPlistKey, p.ClientInfoNames)
	if err != nil {
		return nil, err
	}

	actor, _, _ := adminActor(ctx)
	detail, _, err := s.writeAICatalog(ctx, func(q *repo.Queries) (catalogWrite, error) {
		if err := s.organizationTargetsAllow(ctx, q, p.ID, p.VendorKey, false); err != nil {
			return catalogWrite{}, err
		}
		n, err := q.AdminCreateAIProduct(ctx, repo.AdminCreateAIProductParams{
			ID:              p.ID,
			VendorKey:       p.VendorKey,
			DisplayName:     def.displayName,
			Category:        def.category,
			BundleIds:       def.bundleIDs,
			Binaries:        def.binaries,
			ConfigDirs:      def.configDirs,
			ProcessNames:    def.processNames,
			VersionPlistKey: def.versionPlistKey,
			ClientInfoNames: def.clientInfoNames,
			Actor:           actor.String(),
		})
		if err != nil {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "create ai product").LogError(ctx, s.logger)
		}
		if n > 0 {
			return catalogWrite{productID: p.ID, definition: true, changed: true, removal: false}, nil
		}
		state, err := q.AdminGetAIProductState(ctx, p.ID)
		if err != nil {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "read ai product").LogError(ctx, s.logger)
		}
		if state.Deleted {
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "A deleted AI product already uses the ID %q. Restore it instead.", p.ID)
		}
		return catalogWrite{}, oops.E(oops.CodeConflict, nil, "An AI product with the ID %q already exists.", p.ID)
	})
	if err != nil {
		return nil, err
	}

	s.logAICatalogWrite(ctx, "ai_product:create", p.ID, "")
	return detail, nil
}

func (s *Service) UpdateAIProduct(ctx context.Context, p *gen.UpdateAIProductPayload) (*gen.AdminAIProduct, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if !validCatalogText(p.ID) {
		return nil, oops.E(oops.CodeBadRequest, nil, "id must be valid UTF-8 without NUL")
	}
	revision, err := time.Parse(time.RFC3339Nano, p.Revision)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "revision is not valid")
	}
	def, err := newAIProductDefinition(p.DisplayName, p.Category, p.BundleIds, p.Binaries, p.ConfigDirs, p.ProcessNames, p.VersionPlistKey, p.ClientInfoNames)
	if err != nil {
		return nil, err
	}

	actor, _, _ := adminActor(ctx)
	detail, changed, err := s.writeAICatalog(ctx, func(q *repo.Queries) (catalogWrite, error) {
		current, err := q.AdminGetAIProduct(ctx, p.ID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return catalogWrite{}, oops.E(oops.CodeNotFound, nil, "AI product not found").LogInfo(ctx, s.logger)
		case err != nil:
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "read ai product").LogError(ctx, s.logger)
		case current.Deleted:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "This AI product is deleted. Restore it before editing it.")
		case def.sameAs(current):
			return catalogWrite{productID: p.ID, definition: false, changed: false, removal: false}, nil
		}
		n, err := q.AdminUpdateAIProduct(ctx, repo.AdminUpdateAIProductParams{
			DisplayName:     def.displayName,
			Category:        def.category,
			BundleIds:       def.bundleIDs,
			Binaries:        def.binaries,
			ConfigDirs:      def.configDirs,
			ProcessNames:    def.processNames,
			VersionPlistKey: def.versionPlistKey,
			ClientInfoNames: def.clientInfoNames,
			Actor:           actor.String(),
			ID:              p.ID,
			Revision:        pgtype.Timestamptz{Time: revision, InfinityModifier: pgtype.Finite, Valid: true},
		})
		if err != nil {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "update ai product").LogError(ctx, s.logger)
		}
		if n == 0 {
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "Someone changed this AI product after you opened it. Check their changes, then save again.")
		}
		return catalogWrite{productID: p.ID, definition: true, changed: true, removal: false}, nil
	})
	if err != nil {
		return nil, err
	}

	if changed {
		s.logAICatalogWrite(ctx, "ai_product:update", p.ID, "")
	}
	return detail, nil
}

func (s *Service) DeleteAIProduct(ctx context.Context, p *gen.DeleteAIProductPayload) (*gen.AdminAIProduct, error) {
	return s.setAIProductDeleted(ctx, p.ID, true)
}

func (s *Service) RestoreAIProduct(ctx context.Context, p *gen.RestoreAIProductPayload) (*gen.AdminAIProduct, error) {
	return s.setAIProductDeleted(ctx, p.ID, false)
}

func (s *Service) setAIProductDeleted(ctx context.Context, id string, deleted bool) (*gen.AdminAIProduct, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if !validCatalogText(id) {
		return nil, oops.E(oops.CodeBadRequest, nil, "id must be valid UTF-8 without NUL")
	}

	actor, _, _ := adminActor(ctx)
	var turnedOff []string
	detail, _, err := s.writeAICatalog(ctx, func(q *repo.Queries) (catalogWrite, error) {
		state, err := q.AdminGetAIProductState(ctx, id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return catalogWrite{}, oops.E(oops.CodeNotFound, nil, "AI product not found").LogInfo(ctx, s.logger)
		case err != nil:
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "read ai product").LogError(ctx, s.logger)
		case deleted && state.Deleted:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "This AI product is already deleted.")
		case !deleted && !state.Deleted:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "This AI product is not deleted.")
		}
		if !deleted {
			if err := s.organizationTargetsAllow(ctx, q, id, state.VendorKey, true); err != nil {
				return catalogWrite{}, err
			}
		}
		if _, err := q.AdminSetAIProductDeleted(ctx, repo.AdminSetAIProductDeletedParams{Deleted: deleted, Actor: actor.String(), ID: id}); err != nil {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "set ai product deleted").LogError(ctx, s.logger)
		}
		if !deleted {
			// A document on a host sign-in rejects comes back off.
			documents, err := q.AdminListAIProductDocuments(ctx, id)
			if err != nil {
				return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "list ai product documents").LogError(ctx, s.logger)
			}
			for _, document := range documents {
				if document.Deleted || !document.Enabled || documentHostAllowed(document.Url) == nil {
					continue
				}
				if _, err := q.AdminSetAIProductDocumentEnabled(ctx, repo.AdminSetAIProductDocumentEnabledParams{Enabled: false, Actor: actor.String(), ID: document.ID}); err != nil {
					return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "set ai product document enabled").LogError(ctx, s.logger)
				}
				turnedOff = append(turnedOff, document.ID.String())
			}
		}
		return catalogWrite{productID: id, definition: !deleted, changed: true, removal: deleted}, nil
	})
	if err != nil {
		return nil, err
	}

	action := "ai_product:restore"
	if deleted {
		action = "ai_product:delete"
	}
	s.logAICatalogWrite(ctx, action, id, "")
	for _, documentID := range turnedOff {
		s.logAICatalogWrite(ctx, "ai_product_document:disable", id, documentID)
	}
	if !deleted {
		detail.DocumentsTurnedOff = conv.DefaultSlice(turnedOff, []string{})
	}
	return detail, nil
}

func (s *Service) CreateAIProductDocument(ctx context.Context, p *gen.CreateAIProductDocumentPayload) (*gen.AdminAIProduct, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	if !validCatalogText(p.ProductID) {
		return nil, oops.E(oops.CodeBadRequest, nil, "product_id must be valid UTF-8 without NUL")
	}
	if !validCatalogText(p.URL) {
		return nil, oops.E(oops.CodeBadRequest, nil, "CIMD URL must be valid UTF-8 without NUL.")
	}
	address := p.URL
	if p.IsPattern {
		if err := aivendors.ValidatePattern(address); err != nil {
			return nil, oops.E(oops.CodeBadRequest, nil, "The URL pattern is not valid: %v.", err)
		}
	} else if strings.Contains(address, "*") {
		return nil, oops.E(oops.CodeBadRequest, nil, "An exact CIMD URL can't contain *. Add it as a URL pattern instead.")
	}
	if err := aitargets.ValidateMetadataURL(address, ""); err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "The CIMD URL is not valid: %v.", err)
	}
	if err := documentHostAllowed(address); err != nil {
		return nil, err
	}
	displayName, err := catalogDisplayName("Client name", p.DisplayName)
	if err != nil {
		return nil, err
	}

	actor, _, _ := adminActor(ctx)
	var documentID uuid.UUID
	detail, _, err := s.writeAICatalog(ctx, func(q *repo.Queries) (catalogWrite, error) {
		if err := s.liveAIProduct(ctx, q, p.ProductID, "adding CIMDs"); err != nil {
			return catalogWrite{}, err
		}
		owner, err := q.AdminFindLiveAIProductDocumentByURL(ctx, address)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "find ai product document").LogError(ctx, s.logger)
		case owner.AiProductID == p.ProductID:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "This AI product already has a CIMD with this URL.")
		case owner.ProductDeleted:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "The deleted AI product %s still holds this CIMD URL. Restore it and delete that CIMD first.", owner.ProductDisplayName)
		default:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "%s already has a CIMD with this URL.", owner.ProductDisplayName)
		}

		documentID, err = q.AdminCreateAIProductDocument(ctx, repo.AdminCreateAIProductDocumentParams{
			Url:         address,
			DisplayName: displayName,
			Enabled:     p.Enabled,
			IsPattern:   p.IsPattern,
			Actor:       actor.String(),
			AiProductID: p.ProductID,
		})
		if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok && pgErr.Code == pgerrcode.UniqueViolation {
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "Another CIMD already has this URL.")
		}
		if err != nil {
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "create ai product document").LogError(ctx, s.logger)
		}
		return catalogWrite{productID: p.ProductID, definition: false, changed: true, removal: false}, nil
	})
	if err != nil {
		return nil, err
	}

	s.logAICatalogWrite(ctx, "ai_product_document:create", p.ProductID, documentID.String())
	return detail, nil
}

func (s *Service) SetAIProductDocumentEnabled(ctx context.Context, p *gen.SetAIProductDocumentEnabledPayload) (*gen.AdminAIProduct, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid CIMD id")
	}

	actor, _, _ := adminActor(ctx)
	detail, changed, err := s.writeAICatalogDocument(ctx, id, func(q *repo.Queries, state repo.AdminGetAIProductDocumentStateRow) (bool, error) {
		if state.Enabled == p.Enabled {
			return false, nil
		}
		if p.Enabled {
			documents, err := q.AdminListAIProductDocuments(ctx, state.AiProductID)
			if err != nil {
				return false, oops.E(oops.CodeUnexpected, err, "list ai product documents").LogError(ctx, s.logger)
			}
			for _, document := range documents {
				if document.ID != id {
					continue
				}
				if err := documentHostAllowed(document.Url); err != nil {
					return false, err
				}
			}
		}
		if _, err := q.AdminSetAIProductDocumentEnabled(ctx, repo.AdminSetAIProductDocumentEnabledParams{Enabled: p.Enabled, Actor: actor.String(), ID: id}); err != nil {
			return false, oops.E(oops.CodeUnexpected, err, "set ai product document enabled").LogError(ctx, s.logger)
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}

	if changed {
		action := "ai_product_document:disable"
		if p.Enabled {
			action = "ai_product_document:enable"
		}
		s.logAICatalogWrite(ctx, action, detail.ID, id.String())
	}
	return detail, nil
}

func (s *Service) DeleteAIProductDocument(ctx context.Context, p *gen.DeleteAIProductDocumentPayload) (*gen.AdminAIProduct, error) {
	if _, ok := contextvalues.GetAdminAuthContext(ctx); !ok {
		return nil, oops.C(oops.CodeUnauthorized)
	}

	id, err := uuid.Parse(p.ID)
	if err != nil {
		return nil, oops.E(oops.CodeBadRequest, nil, "invalid CIMD id")
	}

	actor, _, _ := adminActor(ctx)
	detail, _, err := s.writeAICatalogDocument(ctx, id, func(q *repo.Queries, _ repo.AdminGetAIProductDocumentStateRow) (bool, error) {
		if _, err := q.AdminDeleteAIProductDocument(ctx, repo.AdminDeleteAIProductDocumentParams{Actor: actor.String(), ID: id}); err != nil {
			return false, oops.E(oops.CodeUnexpected, err, "delete ai product document").LogError(ctx, s.logger)
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}

	s.logAICatalogWrite(ctx, "ai_product_document:delete", detail.ID, id.String())
	return detail, nil
}

// writeAICatalogDocument runs write on a live document of a live product;
// write reports whether it changed anything. A document change never needs
// the product itself to pass the product rules.
func (s *Service) writeAICatalogDocument(ctx context.Context, id uuid.UUID, write func(*repo.Queries, repo.AdminGetAIProductDocumentStateRow) (bool, error)) (*gen.AdminAIProduct, bool, error) {
	return s.writeAICatalog(ctx, func(q *repo.Queries) (catalogWrite, error) {
		state, err := q.AdminGetAIProductDocumentState(ctx, id)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return catalogWrite{}, oops.E(oops.CodeNotFound, nil, "CIMD not found").LogInfo(ctx, s.logger)
		case err != nil:
			return catalogWrite{}, oops.E(oops.CodeUnexpected, err, "read ai product document").LogError(ctx, s.logger)
		case state.ProductDeleted:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "This AI product is deleted. Restore it before changing its CIMDs.")
		case state.Deleted:
			return catalogWrite{}, oops.E(oops.CodeConflict, nil, "This CIMD is already deleted.")
		}
		changed, err := write(q, state)
		if err != nil {
			return catalogWrite{}, err
		}
		return catalogWrite{productID: state.AiProductID, definition: false, changed: changed, removal: false}, nil
	})
}

// liveAIProduct refuses a missing or deleted product; doing names the refused change.
func (s *Service) liveAIProduct(ctx context.Context, q *repo.Queries, id, doing string) error {
	state, err := q.AdminGetAIProductState(ctx, id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return oops.E(oops.CodeNotFound, nil, "AI product not found").LogInfo(ctx, s.logger)
	case err != nil:
		return oops.E(oops.CodeUnexpected, err, "read ai product").LogError(ctx, s.logger)
	case state.Deleted:
		return oops.E(oops.CodeConflict, nil, "This AI product is deleted. Restore it before %s.", doing)
	}
	return nil
}

// writeAICatalog serializes catalog writes and commits one only if servers
// would still load the catalog it leaves and no organization's own scan
// targets collide with what it adds to devices. It answers with the product
// as the transaction left it, and reports whether anything changed.
func (s *Service) writeAICatalog(ctx context.Context, write func(*repo.Queries) (catalogWrite, error)) (*gen.AdminAIProduct, bool, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "begin ai catalog write").LogError(ctx, s.logger)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(context.WithoutCancel(ctx)) })

	q := repo.New(tx)
	if err := q.AdminLockAICatalog(ctx); err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "lock ai catalog").LogError(ctx, s.logger)
	}
	before, beforeRejection, err := aivendors.Check(ctx, tx, aitargets.ValidateCatalog)
	if err != nil {
		return nil, false, oops.E(oops.CodeUnexpected, err, "read ai catalog").LogError(ctx, s.logger)
	}
	result, err := write(q)
	if err != nil {
		return nil, false, err
	}

	if result.changed {
		checked := ""
		if result.definition {
			checked = result.productID
		}
		after, rejection, err := aivendors.Check(ctx, tx, func(snapshot *aivendors.Snapshot) error {
			return validateEditedAIProduct(snapshot, checked)
		})
		if err != nil {
			return nil, false, oops.E(oops.CodeUnexpected, err, "check ai catalog").LogError(ctx, s.logger)
		}
		switch {
		case rejection != nil:
			if shareable, ok := errors.AsType[*oops.ShareableError](rejection); ok {
				return nil, false, shareable
			}
			return nil, false, oops.E(oops.CodeBadRequest, nil, "Servers would not load the catalog after this change: %v", rejection)
		case beforeRejection != nil:
			// Servers did not serve a rejected catalog's rows, so every default
			// of the catalog this write makes loadable is checked, even on a delete.
			if err := s.newDefaultsAllowed(ctx, q, nil, after); err != nil {
				return nil, false, err
			}
			if err := s.vendorRulesStayNarrow(ctx, q, after); err != nil {
				return nil, false, err
			}
		case !result.removal:
			if err := s.newDefaultsAllowed(ctx, q, before, after); err != nil {
				return nil, false, err
			}
		}
	}

	detail, err := s.aiProductDetail(ctx, q, result.productID)
	if err != nil {
		return nil, false, err
	}
	if result.changed {
		if err := tx.Commit(ctx); err != nil {
			return nil, false, oops.E(oops.CodeUnexpected, err, "commit ai catalog write").LogError(ctx, s.logger)
		}
	}
	return detail, result.changed, nil
}

// newDefaultsAllowed refuses a write that gives devices a default target, or
// a default target a gateway claim, that collides with organizations' own
// targets: an id they use (the default would replace their target), a client
// id or vendor key they claim (the gateway could no longer tell the two
// apart, so their block may stop applying), or room they no longer have in
// the device list. Only what the write adds is checked, so an existing
// collision never blocks an unrelated change. A nil before counts every
// default as added.
func (s *Service) newDefaultsAllowed(ctx context.Context, q *repo.Queries, before, after *aivendors.Snapshot) error {
	beforeIDs := map[string]struct{}{}
	beforeClaims := map[string]struct{}{}
	var beforeDefaults []aitargets.Target
	if before != nil {
		beforeDefaults = aitargets.Defaults(before)
	}
	for _, target := range beforeDefaults {
		beforeIDs[target.ID] = struct{}{}
		for _, claim := range target.GatewayClient.OAuthClientIDs {
			beforeClaims["client:"+claim] = struct{}{}
		}
		for _, claim := range target.GatewayClient.CIMDVendorKeys {
			beforeClaims["vendor:"+claim] = struct{}{}
		}
	}
	afterDefaults := aitargets.Defaults(after)
	var allIDs, newIDs, newClientIDs, newVendorKeys []string
	for _, target := range afterDefaults {
		allIDs = append(allIDs, target.ID)
		if _, existed := beforeIDs[target.ID]; !existed {
			newIDs = append(newIDs, target.ID)
		}
		for _, claim := range target.GatewayClient.OAuthClientIDs {
			if _, existed := beforeClaims["client:"+claim]; !existed {
				newClientIDs = append(newClientIDs, claim)
			}
		}
		for _, claim := range target.GatewayClient.CIMDVendorKeys {
			if _, existed := beforeClaims["vendor:"+claim]; !existed {
				newVendorKeys = append(newVendorKeys, claim)
			}
		}
	}

	if len(newIDs) > 0 {
		sameID, err := q.AdminCountOrganizationTargetsWithIDs(ctx, newIDs)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "count organization scan targets with ids").LogError(ctx, s.logger)
		}
		if sameID > 0 {
			// Name only the ids in use; a write on a rejected catalog checks them all.
			var used []string
			for _, newID := range newIDs {
				n, err := q.AdminCountOrganizationTargetsWithIDs(ctx, []string{newID})
				if err != nil {
					return oops.E(oops.CodeUnexpected, err, "count organization scan targets with id").LogError(ctx, s.logger)
				}
				if n > 0 {
					used = append(used, newID)
				}
			}
			return oops.E(oops.CodeConflict, nil, "%s their own AI tool with the ID %q. Adding this AI product to devices would replace it.", organizationsHave(sameID), strings.Join(used, `", "`))
		}
		// Devices leave OpenWhispr out when that keeps the list within the cap,
		// so it never takes room.
		beforeCount, afterCount := len(beforeIDs), len(afterDefaults)
		if _, ok := beforeIDs[aitargets.OpenWhisprID]; ok {
			beforeCount--
		}
		if slices.Contains(allIDs, aitargets.OpenWhisprID) {
			afterCount--
		}
		over, err := q.AdminCountOrganizationsOverTargetCap(ctx, repo.AdminCountOrganizationsOverTargetCapParams{
			DefaultIds:   conv.DefaultSlice(allIDs, []string{}),
			DefaultCount: int64(afterCount),
			BeforeCount:  int64(beforeCount),
			MaxTargets:   aitargets.MaxTargets,
		})
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "count organizations over the scan target cap").LogError(ctx, s.logger)
		}
		if over > 0 {
			return oops.E(oops.CodeConflict, nil, "%s so many of their own AI tools that devices would get more than %d. Ask them to remove some first.", organizationsHave(over), aitargets.MaxTargets)
		}
	}

	if len(newClientIDs)+len(newVendorKeys) > 0 {
		claiming, err := q.AdminCountOrganizationsClaiming(ctx, repo.AdminCountOrganizationsClaimingParams{
			ClientIds:  conv.DefaultSlice(newClientIDs, []string{}),
			VendorKeys: conv.DefaultSlice(newVendorKeys, []string{}),
		})
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "count organizations claiming catalog matchers").LogError(ctx, s.logger)
		}
		if claiming > 0 {
			var usedClientIDs, usedVendorKeys []string
			for _, clientID := range newClientIDs {
				n, err := q.AdminCountOrganizationsClaiming(ctx, repo.AdminCountOrganizationsClaimingParams{ClientIds: []string{clientID}, VendorKeys: []string{}})
				if err != nil {
					return oops.E(oops.CodeUnexpected, err, "count organizations claiming a client id").LogError(ctx, s.logger)
				}
				if n > 0 {
					usedClientIDs = append(usedClientIDs, clientID)
				}
			}
			for _, vendorKey := range newVendorKeys {
				n, err := q.AdminCountOrganizationsClaiming(ctx, repo.AdminCountOrganizationsClaimingParams{ClientIds: []string{}, VendorKeys: []string{vendorKey}})
				if err != nil {
					return oops.E(oops.CodeUnexpected, err, "count organizations claiming a vendor key").LogError(ctx, s.logger)
				}
				if n > 0 {
					usedVendorKeys = append(usedVendorKeys, vendorKey)
				}
			}
			what := fmt.Sprintf("the CIMD URL %q", strings.Join(usedClientIDs, `", "`))
			if len(usedClientIDs) == 0 {
				what = fmt.Sprintf("vendor key %q", strings.Join(usedVendorKeys, `", "`))
			}
			return oops.E(oops.CodeConflict, nil, "%s their own AI tool that already uses %s. If the catalog used it too, Speakeasy couldn't tell which one an MCP sign-in belongs to, and their saved blocks might stop applying. Leave it off, or ask them to remove it from their tool.", organizationsHave(claiming), what)
		}
	}
	return nil
}

// vendorRulesStayNarrow refuses a catalog in which a vendor organizations
// have a rule on belongs to more than one live product. Organizations can
// only name a vendor with one product, and staff writes keep it that way, so
// this only finds rows servers never served.
func (s *Service) vendorRulesStayNarrow(ctx context.Context, q *repo.Queries, after *aivendors.Snapshot) error {
	products := map[string]int{}
	for _, product := range after.Products() {
		products[product.VendorKey]++
	}
	for vendorKey, n := range products {
		if n < 2 {
			continue
		}
		naming, err := q.AdminCountOrganizationsNamingVendorKey(ctx, vendorKey)
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "count organizations naming vendor key").LogError(ctx, s.logger)
		}
		if naming > 0 {
			return oops.E(oops.CodeConflict, nil, "%s a rule on vendor key %q, and %d AI products would use it once the catalog loads again. Those rules would cover all of them. Ask them to remove the rule first.", organizationsHave(naming), vendorKey, n)
		}
	}
	return nil
}

// organizationTargetsAllow refuses a product organizations' own scan targets
// would collide with: one under the same id, or one naming its vendor key,
// whose matcher would widen to cover a second product. A restore that leaves
// the vendor with one live product only gives the targets back what they
// were written against.
func (s *Service) organizationTargetsAllow(ctx context.Context, q *repo.Queries, id, vendorKey string, restoring bool) error {
	sameID, err := q.AdminCountOrganizationTargetsWithIDs(ctx, []string{id})
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count organization scan targets with id").LogError(ctx, s.logger)
	}
	if sameID > 0 {
		next := "Choose a different ID."
		if restoring {
			next = "This AI product can't be restored while they do."
		}
		return oops.E(oops.CodeConflict, nil, "%s their own AI tool with the ID %q. The catalog's AI product would replace it. %s", organizationsHave(sameID), id, next)
	}
	naming, err := q.AdminCountOrganizationsNamingVendorKey(ctx, vendorKey)
	if err != nil {
		return oops.E(oops.CodeUnexpected, err, "count organizations naming vendor key").LogError(ctx, s.logger)
	}
	if naming == 0 {
		return nil
	}
	if restoring {
		others, err := q.AdminCountOtherLiveAIProductsWithVendorKey(ctx, repo.AdminCountOtherLiveAIProductsWithVendorKeyParams{VendorKey: vendorKey, ID: id})
		if err != nil {
			return oops.E(oops.CodeUnexpected, err, "count products with vendor key").LogError(ctx, s.logger)
		}
		if others == 0 {
			return nil
		}
		return oops.E(oops.CodeConflict, nil, "%s a rule on vendor key %q, and another AI product now uses it. Restoring this AI product would make those rules cover both.", organizationsHave(naming), vendorKey)
	}
	return oops.E(oops.CodeConflict, nil, "%s a rule on vendor key %q. Adding another AI product with this vendor key would make those rules cover it too. Choose a different vendor key.", organizationsHave(naming), vendorKey)
}

// documentHostAllowed refuses an address on a host the sign-in resolver
// always rejects. A pattern's wildcard never reaches the host.
func documentHostAllowed(address string) error {
	parsed, err := url.Parse(strings.ReplaceAll(address, "*", "x"))
	if err == nil && oauthwire.IsCaptureHost(parsed.Hostname()) {
		return oops.E(oops.CodeBadRequest, nil, "MCP sign-in always rejects client_ids on %s, so this CIMD could never admit a client.", parsed.Hostname())
	}
	return nil
}

func organizationsHave(n int64) string {
	if n == 1 {
		return "1 organization has"
	}
	return fmt.Sprintf("%d organizations have", n)
}

// sameAs reports whether current already holds this definition.
func (d aiProductDefinition) sameAs(current repo.AdminGetAIProductRow) bool {
	return d.displayName == current.DisplayName &&
		d.category == current.Category &&
		slices.Equal(d.bundleIDs, current.BundleIds) &&
		slices.Equal(d.binaries, current.Binaries) &&
		slices.Equal(d.configDirs, current.ConfigDirs) &&
		slices.Equal(d.processNames, current.ProcessNames) &&
		d.versionPlistKey == current.VersionPlistKey &&
		slices.Equal(d.clientInfoNames, current.ClientInfoNames)
}

// validateEditedAIProduct holds the product whose definition a write set, if
// any, to the organization scan target rules and the reported-name rules,
// then the catalog to what servers load.
func validateEditedAIProduct(snapshot *aivendors.Snapshot, id string) error {
	if product, live := snapshot.LiveProduct(id); id != "" && live {
		if err := reportedNameConflict(snapshot, product); err != nil {
			return err
		}
		if target, scanned := aitargets.DefaultByID(snapshot, id); scanned {
			if err := aitargets.ValidateTarget(snapshot, target, nil); err != nil {
				return oops.E(oops.CodeBadRequest, nil, "Device signatures are not valid: %v", err)
			}
		}
	}
	if err := aitargets.ValidateCatalog(snapshot); err != nil {
		return fmt.Errorf("validate catalog: %w", err)
	}
	return nil
}

// reportedNameConflict refuses a reported name that folds to another
// product's, or to a built-in alias of another product, since attribution
// could then name either.
func reportedNameConflict(snapshot *aivendors.Snapshot, product aivendors.Product) error {
	for _, name := range product.ClientInfoNames {
		if identity, ok := aivendors.Identify(name); ok && identity.ProductID != product.ID {
			return oops.E(oops.CodeConflict, nil, "Reported name %q matches a name the built-in list gives %s.", name, identity.ProductID)
		}
		keys := aivendors.ReportedNameKeys(name)
		for _, other := range snapshot.Products() {
			if other.ID == product.ID {
				continue
			}
			for _, otherName := range other.ClientInfoNames {
				if slices.ContainsFunc(aivendors.ReportedNameKeys(otherName), func(key string) bool { return slices.Contains(keys, key) }) {
					return oops.E(oops.CodeConflict, nil, "Reported name %q matches %q, a reported name of %s.", name, otherName, other.DisplayName)
				}
			}
		}
	}
	return nil
}

// logAICatalogWrite records one committed staff write; the catalog is global,
// so there is no organization audit log for it.
func (s *Service) logAICatalogWrite(ctx context.Context, action, productID, documentID string) {
	actor, _, _ := adminActor(ctx)
	attrs := []any{
		attr.SlogAuditAction(action),
		attr.SlogAuthorizationActorID(actor.String()),
		attr.SlogAIProductID(productID),
	}
	if documentID != "" {
		attrs = append(attrs, attr.SlogAIProductDocumentID(documentID))
	}
	s.logger.InfoContext(ctx, "ai catalog changed", attrs...)
}
