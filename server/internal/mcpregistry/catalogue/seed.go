package catalogue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
)

const catalogNamespace = "com.speakeasy.ai/catalog"

// IconStore stores an entry's server icon as a publicly served image and
// returns its URL in the current environment. Storing the same bytes again
// returns the same URL.
type IconStore interface {
	StoreIcon(ctx context.Context, data []byte, contentType string) (string, error)
}

// seedOperator names the catalogue seed in platform asset audit logs.
const seedOperator = "mcp-catalogue-seed"

type platformIconStore struct {
	assets *assets.Service
	base   *url.URL
	logger *slog.Logger
}

// NewPlatformIconStore stores server icons as platform-tier images, the
// same way staff uploads do, served from base.
func NewPlatformIconStore(svc *assets.Service, base *url.URL, logger *slog.Logger) IconStore {
	return &platformIconStore{assets: svc, base: base, logger: logger}
}

func (s *platformIconStore) StoreIcon(ctx context.Context, data []byte, contentType string) (string, error) {
	result, err := s.assets.StorePlatformImage(ctx, s.logger, seedOperator, bytes.NewReader(data), int64(len(data)), contentType)
	if err != nil {
		return "", fmt.Errorf("store platform image: %w", err)
	}
	id, err := uuid.Parse(result.Asset.ID)
	if err != nil {
		return "", fmt.Errorf("parse stored asset id: %w", err)
	}
	return assets.ServeImageURL(s.base, id), nil
}

// Result counts what Apply did.
type Result struct {
	Created   int
	Updated   int
	Unchanged int
}

// Remote is one endpoint of an entry's default version.
type Remote struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// SeedFields are the values Apply reads from an entry's default version.
type SeedFields struct {
	Name             string
	Remotes          []Remote
	IconURL          string
	DocumentationURL string
	SupportsDCR      bool
	// Mapping is nil when the entry has no Okta namespace.
	Mapping *mcpregistry.OktaMapping

	icon json.RawMessage
}

// SeedFields decodes the values Apply merges into an existing record. Keys
// are matched exactly, as the registry reads them.
func (e Entry) SeedFields() (SeedFields, error) {
	raw := e.Default()
	root, err := object(raw)
	if err != nil {
		return SeedFields{}, fmt.Errorf("%s: decode record: %w", e.Name, err)
	}
	server, err := object(root["server"])
	if err != nil {
		return SeedFields{}, fmt.Errorf("%s: decode server: %w", e.Name, err)
	}
	meta, err := object(root["_meta"])
	if err != nil {
		return SeedFields{}, fmt.Errorf("%s: decode _meta: %w", e.Name, err)
	}
	catalog, err := object(meta[catalogNamespace])
	if err != nil {
		return SeedFields{}, fmt.Errorf("%s: decode catalog metadata: %w", e.Name, err)
	}
	var supportsDCR bool
	if v, ok := catalog["supportsDcr"]; ok {
		if err := json.Unmarshal(v, &supportsDCR); err != nil {
			return SeedFields{}, fmt.Errorf("%s: decode supportsDcr: %w", e.Name, err)
		}
	}
	fields := SeedFields{
		Name:             e.Name,
		Remotes:          nil,
		IconURL:          "",
		DocumentationURL: stringField(catalog, "documentationUrl"),
		SupportsDCR:      supportsDCR,
		Mapping:          nil,
		icon:             nil,
	}
	var remotes, icons []json.RawMessage
	if v, ok := server["remotes"]; ok {
		if err := json.Unmarshal(v, &remotes); err != nil {
			return SeedFields{}, fmt.Errorf("%s: decode remotes: %w", e.Name, err)
		}
	}
	for _, r := range remotes {
		remote, err := object(r)
		if err != nil {
			return SeedFields{}, fmt.Errorf("%s: decode remote: %w", e.Name, err)
		}
		fields.Remotes = append(fields.Remotes, Remote{Type: stringField(remote, "type"), URL: stringField(remote, "url")})
	}
	if v, ok := server["icons"]; ok {
		if err := json.Unmarshal(v, &icons); err != nil {
			return SeedFields{}, fmt.Errorf("%s: decode icons: %w", e.Name, err)
		}
	}
	if len(icons) > 0 {
		icon, err := object(icons[0])
		if err != nil {
			return SeedFields{}, fmt.Errorf("%s: decode icon: %w", e.Name, err)
		}
		fields.IconURL = stringField(icon, "src")
		fields.icon = icons[0]
	}
	mapping, err := mcpregistry.ParseOktaMapping(raw)
	switch {
	case errors.Is(err, mcpregistry.ErrNoOktaMapping):
	case err != nil:
		return SeedFields{}, fmt.Errorf("%s: %w", e.Name, err)
	default:
		fields.Mapping = &mapping
	}
	return fields, nil
}

// Apply writes the embedded catalogue to the registry. icons stores server
// icons; when nil, entries are seeded without them and a warning is logged.
func Apply(ctx context.Context, logger *slog.Logger, svc *mcpregistry.Service, icons IconStore) (Result, error) {
	entries, err := Load()
	if err != nil {
		return Result{}, fmt.Errorf("load catalogue: %w", err)
	}
	return ApplyEntries(ctx, logger, svc, entries, icons)
}

// ApplyEntries creates missing entries from their default version and, on
// existing ones, adds the Okta names and fields they lack. It never removes
// or replaces what an entry already has, so edits made in the registry editor
// survive. It is safe to run repeatedly.
//
// Every version of every entry is validated before the first write, so an
// invalid catalogue changes nothing.
//
// Code does not yet own existing entries: making the repository authoritative
// is a later step of the code-driven catalogue plan.
func ApplyEntries(ctx context.Context, logger *slog.Logger, svc *mcpregistry.Service, entries []Entry, icons IconStore) (Result, error) {
	if errs := Validate(entries, svc); len(errs) > 0 {
		return Result{}, fmt.Errorf("invalid catalogue: %w", errors.Join(errs...))
	}
	var result Result
	for _, e := range entries {
		outcome, err := apply(ctx, logger, svc, icons, e)
		if err != nil {
			return result, fmt.Errorf("seed %s: %w", e.Name, err)
		}
		logger.InfoContext(ctx, "mcp catalogue seed applied", attr.SlogRegistryEntryName(e.Name), attr.SlogRegistrySeedOutcome(outcome))
		switch outcome {
		case "created":
			result.Created++
		case "updated":
			result.Updated++
		default:
			result.Unchanged++
		}
	}
	return result, nil
}

// serverIcon stores the entry's server icon and returns it as a
// server.icons item. It returns nil when the entry has no server icon or
// there is no store to put it in.
func serverIcon(ctx context.Context, logger *slog.Logger, icons IconStore, e Entry) (json.RawMessage, error) {
	if e.ServerIcon == nil {
		return nil, nil
	}
	if icons == nil {
		logger.WarnContext(ctx, "mcp catalogue seed has no icon store; entry seeded without its server icon", attr.SlogRegistryEntryName(e.Name))
		return nil, nil
	}
	sizes, err := serverIconSizes(e.ServerIcon)
	if err != nil {
		return nil, err
	}
	src, err := icons.StoreIcon(ctx, e.ServerIcon, "image/png")
	if err != nil {
		return nil, fmt.Errorf("store server icon: %w", err)
	}
	icon, err := json.Marshal(map[string]any{"src": src, "mimeType": "image/png", "sizes": []string{sizes}})
	if err != nil {
		return nil, fmt.Errorf("encode server icon: %w", err)
	}
	return icon, nil
}

func apply(ctx context.Context, logger *slog.Logger, svc *mcpregistry.Service, icons IconStore, e Entry) (string, error) {
	fields, err := e.SeedFields()
	if err != nil {
		return "", err
	}
	existing, err := svc.GetByName(ctx, e.Name)
	switch {
	case errors.Is(err, mcpregistry.ErrNotFound):
		record := e.Default()
		if fields.icon == nil {
			icon, err := serverIcon(ctx, logger, icons, e)
			if err != nil {
				return "", err
			}
			if record, _, err = withIcon(record, icon); err != nil {
				return "", err
			}
		}
		create := svc.Create
		if !e.Published {
			create = svc.CreateUnpublished
		}
		if _, err := create(ctx, record); err != nil {
			return "", fmt.Errorf("create: %w", err)
		}
		return "created", nil
	case err != nil:
		return "", fmt.Errorf("lookup: %w", err)
	}
	// Only store the server icon when the record would take it, so an
	// unchanged entry never writes an asset.
	if fields.icon == nil && !hasServerIcons(existing.Data) {
		if fields.icon, err = serverIcon(ctx, logger, icons, e); err != nil {
			return "", err
		}
	}

	// Staff edit the same namespaces in the registry editor, so the seed only
	// adds what is missing. A namespace it cannot decode is theirs to fix.
	data := existing.Data
	mappingAdded := false
	var merged mcpregistry.OktaMapping
	if fields.Mapping != nil {
		current, err := mcpregistry.ParseOktaMapping(existing.Data)
		if err != nil && !errors.Is(err, mcpregistry.ErrNoOktaMapping) {
			return "", fmt.Errorf("decode okta mapping: %w", err)
		}
		merged, mappingAdded = mergeMapping(current, *fields.Mapping)
	}
	data, iconAdded, err := withIcon(data, fields.icon)
	if err != nil {
		return "", err
	}
	// Only true is ever written. An absent supportsDcr lets catalog listings
	// fall back to discovered auth metadata, which an explicit false would
	// override. A stored value is also never replaced, so a seeded false
	// would stop a later seed from setting it to true.
	dcrAdded := false
	if fields.SupportsDCR {
		if data, dcrAdded, err = withCatalogField(data, "supportsDcr", true); err != nil {
			return "", err
		}
	}
	docsAdded := false
	if fields.DocumentationURL != "" {
		if data, docsAdded, err = withCatalogField(data, "documentationUrl", fields.DocumentationURL); err != nil {
			return "", err
		}
	}
	if !mappingAdded && !iconAdded && !dcrAdded && !docsAdded {
		// Nothing to write, but a stored record that no longer meets the
		// contract is reported rather than silently left alone.
		if issues := svc.ValidateStored(existing.Data); len(issues) > 0 {
			return "", &mcpregistry.InvalidError{Issues: issues}
		}
		return "unchanged", nil
	}
	if mappingAdded {
		if data, err = withMapping(data, merged); err != nil {
			return "", err
		}
	}
	if _, err := svc.Save(ctx, existing.ID, mcpregistry.Token(existing), data); err != nil {
		return "", fmt.Errorf("save: %w", err)
	}
	return "updated", nil
}

// withMapping replaces only the Okta namespace, keeping every other byte of
// the stored record as raw JSON.
func withMapping(data json.RawMessage, mapping mcpregistry.OktaMapping) (json.RawMessage, error) {
	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}
	var meta map[string]json.RawMessage
	if raw, ok := root["_meta"]; ok {
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, fmt.Errorf("decode metadata: %w", err)
		}
	}
	// A stored "_meta": null decodes to a nil map; repair it rather than panic.
	if meta == nil {
		meta = map[string]json.RawMessage{}
	}
	encoded, err := encodeMapping(mapping)
	if err != nil {
		return nil, err
	}
	meta[mcpregistry.OktaNamespace] = encoded
	rawMeta, err := json.Marshal(meta)
	if err != nil {
		return nil, fmt.Errorf("encode metadata: %w", err)
	}
	root["_meta"] = rawMeta
	out, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("encode record: %w", err)
	}
	return out, nil
}

// withIcon gives a stored record the entry's first icon only when it has
// none, so an icon staff chose is never replaced.
func withIcon(data json.RawMessage, icon json.RawMessage) (json.RawMessage, bool, error) {
	if len(icon) == 0 {
		return data, false, nil
	}
	var root, server map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, false, fmt.Errorf("decode record: %w", err)
	}
	if err := json.Unmarshal(root["server"], &server); err != nil {
		return nil, false, fmt.Errorf("decode server: %w", err)
	}
	var icons []json.RawMessage
	if raw, ok := server["icons"]; ok {
		if err := json.Unmarshal(raw, &icons); err != nil {
			return nil, false, fmt.Errorf("decode icons: %w", err)
		}
	}
	if len(icons) > 0 {
		return data, false, nil
	}
	encoded, err := json.Marshal([]json.RawMessage{icon})
	if err != nil {
		return nil, false, fmt.Errorf("encode icons: %w", err)
	}
	server["icons"] = encoded
	if root["server"], err = json.Marshal(server); err != nil {
		return nil, false, fmt.Errorf("encode server: %w", err)
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, false, fmt.Errorf("encode record: %w", err)
	}
	return out, true, nil
}

// withCatalogField sets one field of the catalog namespace only when the
// stored record has no value for it, so a value staff set is never replaced.
// value is stored as its JSON encoding without a type check, so it must match
// the type the registry contract (mcpregistry/contract) gives key: a string
// for documentationUrl, a bool for supportsDcr.
func withCatalogField(data json.RawMessage, key string, value any) (json.RawMessage, bool, error) {
	var root, meta, catalog map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, false, fmt.Errorf("decode record: %w", err)
	}
	if raw, ok := root["_meta"]; ok {
		if err := json.Unmarshal(raw, &meta); err != nil {
			return nil, false, fmt.Errorf("decode metadata: %w", err)
		}
	}
	if meta == nil {
		meta = map[string]json.RawMessage{}
	}
	if raw, ok := meta[catalogNamespace]; ok {
		if err := json.Unmarshal(raw, &catalog); err != nil {
			return nil, false, fmt.Errorf("decode catalog metadata: %w", err)
		}
	}
	if catalog == nil {
		catalog = map[string]json.RawMessage{}
	}
	if _, ok := catalog[key]; ok {
		return data, false, nil
	}
	var err error
	if catalog[key], err = json.Marshal(value); err != nil {
		return nil, false, fmt.Errorf("encode catalog field %s: %w", key, err)
	}
	if meta[catalogNamespace], err = json.Marshal(catalog); err != nil {
		return nil, false, fmt.Errorf("encode catalog metadata: %w", err)
	}
	if root["_meta"], err = json.Marshal(meta); err != nil {
		return nil, false, fmt.Errorf("encode metadata: %w", err)
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, false, fmt.Errorf("encode record: %w", err)
	}
	return out, true, nil
}

// encodeMapping writes a non-nil empty mode list, which the struct's
// omitempty tag would drop: staff use it to say no mode is usable.
func encodeMapping(mapping mcpregistry.OktaMapping) (json.RawMessage, error) {
	namespace := map[string]any{"oinNames": mapping.OINNames}
	if mapping.OINIntegrationID != "" {
		namespace["oinIntegrationId"] = mapping.OINIntegrationID
	}
	if mapping.XAASignOnModes != nil {
		namespace["xaaSignOnModes"] = mapping.XAASignOnModes
	}
	if mapping.XAAIssuer != "" {
		namespace["xaaIssuer"] = mapping.XAAIssuer
	}
	encoded, err := json.Marshal(namespace)
	if err != nil {
		return nil, fmt.Errorf("encode mapping: %w", err)
	}
	return encoded, nil
}

// mergeMapping adds the entry's values to a stored mapping without replacing
// anything: names staff added stay, and a field staff set, including an
// explicitly empty mode list, is kept.
func mergeMapping(stored, seed mcpregistry.OktaMapping) (mcpregistry.OktaMapping, bool) {
	merged, changed := stored, false
	merged.OINNames = slices.Clone(stored.OINNames)
	for _, name := range seed.OINNames {
		if !slices.Contains(merged.OINNames, name) {
			merged.OINNames = append(merged.OINNames, name)
			changed = true
		}
	}
	if merged.OINIntegrationID == "" && seed.OINIntegrationID != "" {
		merged.OINIntegrationID = seed.OINIntegrationID
		changed = true
	}
	if merged.XAASignOnModes == nil && len(seed.XAASignOnModes) > 0 {
		merged.XAASignOnModes = slices.Clone(seed.XAASignOnModes)
		changed = true
	}
	if merged.XAAIssuer == "" && seed.XAAIssuer != "" {
		merged.XAAIssuer = seed.XAAIssuer
		changed = true
	}
	return merged, changed
}
