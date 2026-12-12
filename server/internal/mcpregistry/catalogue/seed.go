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
	"time"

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
	// Released counts entries removed from the catalogue that were
	// unpublished and went back to staff ownership.
	Released int
	// Retired counts promotion overlays unpublished because a published
	// code entry lists the same endpoint.
	Retired int
	// Stale is true when a newer catalogue had already been synced, so
	// nothing was written.
	Stale bool
}

// Remote is one endpoint of an entry version.
type Remote struct {
	Type string `json:"type"`
	URL  string `json:"url"`
	// Headers is the remote's header definitions as authored, or nil.
	Headers json.RawMessage `json:"headers,omitempty"`
}

// SameHeaders reports whether two remotes define the same headers.
// Formatting and key order do not count, and an absent, null or empty list
// all mean no headers.
func (r Remote) SameHeaders(other Remote) bool {
	return sameJSON(definedHeaders(r.Headers), definedHeaders(other.Headers))
}

// definedHeaders returns nil for headers that define nothing.
func definedHeaders(raw json.RawMessage) json.RawMessage {
	if jsonEqual(raw, []byte("null")) || jsonEqual(raw, []byte("[]")) {
		return nil
	}
	return raw
}

// SeedFields are the values tests and tools read from an entry's default
// version.
type SeedFields struct {
	Name             string
	Remotes          []Remote
	IconURL          string
	DocumentationURL string
	SupportsDCR      bool
	// Mapping is nil when the entry has no Okta namespace.
	Mapping *mcpregistry.OktaMapping
}

// SeedFields decodes an entry's default version. Keys are matched exactly,
// as the registry reads them.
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
		fields.Remotes = append(fields.Remotes, Remote{Type: stringField(remote, "type"), URL: stringField(remote, "url"), Headers: nil})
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

// CodeOwned reports whether the embedded catalogue owns an entry name. Its
// result is fixed at build time, so wire it into registry services at
// startup.
func CodeOwned() (func(name string) bool, error) {
	entries, err := Load()
	if err != nil {
		return nil, fmt.Errorf("load catalogue: %w", err)
	}
	names := make(map[string]struct{}, len(entries))
	for _, e := range entries {
		names[e.Name] = struct{}{}
	}
	return func(name string) bool {
		_, ok := names[name]
		return ok
	}, nil
}

// CodeSecretSlots reports the secret slots each embedded entry declares. Its
// result is fixed at build time, so wire it into registry services at
// startup.
func CodeSecretSlots() (func(name string) []SecretSlot, error) {
	entries, err := Load()
	if err != nil {
		return nil, fmt.Errorf("load catalogue: %w", err)
	}
	slots := map[string][]SecretSlot{}
	for _, e := range entries {
		if len(e.Secrets) > 0 {
			slots[e.Name] = e.Secrets
		}
	}
	return func(name string) []SecretSlot {
		return slices.Clone(slots[name])
	}, nil
}

// EntrySecretSlots returns the secret slots the named embedded entry
// declares, or none when the catalogue has no such entry.
func EntrySecretSlots(name string) ([]SecretSlot, error) {
	entries, err := Load()
	if err != nil {
		return nil, fmt.Errorf("load catalogue: %w", err)
	}
	for _, e := range entries {
		if e.Name == name {
			return slices.Clone(e.Secrets), nil
		}
	}
	return nil, nil
}

// CodeIcons reports which catalog icon slots each embedded entry's
// repository icons own: icon.svg owns the light slot and icon-dark.svg the
// dark one. Wire it into registry services at startup.
func CodeIcons() (func(name string) (light, dark bool), error) {
	entries, err := Load()
	if err != nil {
		return nil, fmt.Errorf("load catalogue: %w", err)
	}
	type slots struct{ light, dark bool }
	owned := make(map[string]slots, len(entries))
	for _, e := range entries {
		if e.Icons.Light != nil || e.Icons.Dark != nil {
			owned[e.Name] = slots{light: e.Icons.Light != nil, dark: e.Icons.Dark != nil}
		}
	}
	return func(name string) (bool, bool) {
		s := owned[name]
		return s.light, s.dark
	}, nil
}

// Apply writes the embedded catalogue to the registry. icons stores server
// and catalog icons; when nil, new entries are seeded without them and
// existing entries keep the icons they have. generation orders catalogues:
// see ApplyEntries.
func Apply(ctx context.Context, logger *slog.Logger, svc *mcpregistry.Service, icons IconStore, generation time.Time) (Result, error) {
	entries, err := Load()
	if err != nil {
		return Result{}, fmt.Errorf("load catalogue: %w", err)
	}
	return ApplyEntries(ctx, logger, svc, entries, icons, generation)
}

// ApplyEntries makes the registry match the code catalogue. Each entry's
// default version and publication state replace what is stored under its
// server name, keeping the row ID that installations reference. Entries not
// in the catalogue, such as promoted ones, are left alone. Every replaced
// part is logged as drift, so an edit made outside the repository is
// visible rather than silently lost.
//
// Every version of every entry is validated first, and all writes happen in
// one transaction, so an invalid catalogue or a failed write changes
// nothing. It is safe to run repeatedly.
//
// generation is the commit time of the build carrying entries. A catalogue
// with an earlier generation than the last one synced is older, and is
// logged and skipped rather than written. To undo a catalogue change, land
// a revert rather than deploying an older build.
func ApplyEntries(ctx context.Context, logger *slog.Logger, svc *mcpregistry.Service, entries []Entry, icons IconStore, generation time.Time) (Result, error) {
	if errs := Validate(entries, svc); len(errs) > 0 {
		return Result{}, fmt.Errorf("invalid catalogue: %w", errors.Join(errs...))
	}
	records := make([]mcpregistry.SyncRecord, 0, len(entries))
	for _, e := range entries {
		record, err := syncRecord(ctx, logger, icons, e)
		if err != nil {
			return Result{}, fmt.Errorf("seed %s: %w", e.Name, err)
		}
		records = append(records, record)
	}
	outcomes, err := svc.Sync(ctx, generation, records)
	var stale *mcpregistry.StaleSyncError
	switch {
	case errors.As(err, &stale):
		logger.WarnContext(ctx, "mcp catalogue seed skipped: a newer catalogue is already synced",
			attr.SlogRegistrySeedGeneration(stale.Generation), attr.SlogRegistrySeedAppliedGeneration(stale.Applied))
		return Result{Created: 0, Updated: 0, Unchanged: 0, Released: 0, Retired: 0, Stale: true}, nil
	case err != nil:
		return Result{}, fmt.Errorf("sync catalogue: %w", err)
	}
	var result Result
	for _, o := range outcomes {
		switch o.Outcome {
		case "created":
			result.Created++
		case "updated":
			result.Updated++
			logger.WarnContext(ctx, "mcp catalogue seed replaced registry drift", attr.SlogRegistryEntryName(o.Name), attr.SlogRegistrySeedDrift(o.Drift))
		case "released":
			result.Released++
			logger.InfoContext(ctx, "mcp catalogue seed unpublished an entry removed from code", attr.SlogRegistryEntryName(o.Name))
		case "retired":
			result.Retired++
			logger.WarnContext(ctx, "mcp catalogue seed retired a promotion overlay replaced by a code entry", attr.SlogRegistryEntryName(o.Name))
		default:
			result.Unchanged++
		}
		logger.InfoContext(ctx, "mcp catalogue seed applied", attr.SlogRegistryEntryName(o.Name), attr.SlogRegistrySeedOutcome(o.Outcome))
	}
	return result, nil
}

// syncRecord builds the record Sync writes for an entry. Icons are stored
// first, outside the sync transaction: storing the same bytes again is a
// no-op, so an aborted sync leaves at most an unused asset.
func syncRecord(ctx context.Context, logger *slog.Logger, icons IconStore, e Entry) (mcpregistry.SyncRecord, error) {
	record := mcpregistry.SyncRecord{Data: e.Default(), Published: e.Published, KeepServerIcons: false}
	needsServerIcon := e.ServerIcon != nil && !hasServerIcons(record.Data)
	hasCatalogIcons := e.Icons.Light != nil || e.Icons.Dark != nil
	if icons == nil {
		if needsServerIcon || hasCatalogIcons {
			logger.WarnContext(ctx, "mcp catalogue seed has no icon store; entry synced without its repository icons", attr.SlogRegistryEntryName(e.Name))
		}
		record.KeepServerIcons = needsServerIcon
		return record, nil
	}
	if needsServerIcon {
		icon, err := serverIcon(ctx, icons, e)
		if err != nil {
			return mcpregistry.SyncRecord{}, err
		}
		if record.Data, err = withIcon(record.Data, icon); err != nil {
			return mcpregistry.SyncRecord{}, err
		}
	}
	if hasCatalogIcons {
		catalogIcons, err := storeCatalogIcons(ctx, icons, e.Icons)
		if err != nil {
			return mcpregistry.SyncRecord{}, err
		}
		if record.Data, err = mcpregistry.WithCatalogIcons(record.Data, catalogIcons); err != nil {
			return mcpregistry.SyncRecord{}, fmt.Errorf("set catalog icons: %w", err)
		}
	}
	return record, nil
}

// storeCatalogIcons stores an entry's curated SVG icons and returns them as
// the record's catalog icons. A slot without a file stays empty, so Sync
// keeps any icon staff uploaded for it.
func storeCatalogIcons(ctx context.Context, store IconStore, icons Icons) (mcpregistry.CatalogIcons, error) {
	result := mcpregistry.CatalogIcons{Default: nil, Dark: nil}
	for _, slot := range []struct {
		data []byte
		dst  **mcpregistry.CatalogIcon
	}{{icons.Light, &result.Default}, {icons.Dark, &result.Dark}} {
		if slot.data == nil {
			continue
		}
		src, err := store.StoreIcon(ctx, slot.data, "image/svg+xml")
		if err != nil {
			return mcpregistry.CatalogIcons{}, fmt.Errorf("store catalog icon: %w", err)
		}
		*slot.dst = &mcpregistry.CatalogIcon{Src: src, MimeType: "image/svg+xml", Sizes: []string{"any"}}
	}
	return result, nil
}

// serverIcon stores the entry's server icon and returns it as a
// server.icons item.
func serverIcon(ctx context.Context, icons IconStore, e Entry) (json.RawMessage, error) {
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

// withIcon sets a record's server.icons to the one icon given.
func withIcon(data json.RawMessage, icon json.RawMessage) (json.RawMessage, error) {
	var root, server map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode record: %w", err)
	}
	if err := json.Unmarshal(root["server"], &server); err != nil {
		return nil, fmt.Errorf("decode server: %w", err)
	}
	encoded, err := json.Marshal([]json.RawMessage{icon})
	if err != nil {
		return nil, fmt.Errorf("encode icons: %w", err)
	}
	server["icons"] = encoded
	if root["server"], err = json.Marshal(server); err != nil {
		return nil, fmt.Errorf("encode server: %w", err)
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("encode record: %w", err)
	}
	return out, nil
}
