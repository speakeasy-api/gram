package mcpregistry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

// SyncRecord is the state a code-owned entry must have after a sync.
type SyncRecord struct {
	Data      json.RawMessage
	Published bool
	// KeepServerIcons keeps an existing entry's stored server.icons when Data
	// has none. Use it when the record's own icon could not be stored, so a
	// sync without an icon store never strips icons.
	KeepServerIcons bool
	// ClearIcons prevents carrying forward the selected curated SVG slots.
	ClearIcons CatalogIconClears
}

// CatalogIconClears marks curated SVG slots to clear. The zero value keeps
// existing icons when neither slot has an authored replacement.
type CatalogIconClears struct {
	Light bool `json:"light,omitempty"`
	Dark  bool `json:"dark,omitempty"`
}

// SyncOutcome reports what Sync did to one record. Drift lists the parts of
// the stored entry that differed from code and were replaced: "published",
// "server.<key>" or "_meta.<namespace>".
type SyncOutcome struct {
	Name    string
	Outcome string
	Drift   []string
}

// Sync makes every record's entry match it exactly, creating missing entries
// and replacing the record and publication state of existing ones, keyed by
// server name so row IDs are kept. It runs in one transaction: if any record
// is invalid, too large or conflicts with another entry's Okta names, nothing
// is written.
//
// Sync is for code-owned catalogue entries only. It bypasses the
// endpoint-structure freeze that protects staff edits, because a code change
// to remotes is reviewed in a pull request.
//
// records must be the whole code catalogue. Every synced entry is marked
// SourceCode, and any entry an earlier sync marked SourceCode that is not
// in records is unpublished and goes back to SourceDatabase, so staff can
// edit it again.
//
// generation orders catalogues: it is the commit time of the build that
// carries records. When an earlier sync recorded a later generation,
// records is an older catalogue, and Sync writes nothing and returns a
// *StaleSyncError. An equal generation is the same build syncing again, and
// syncs.
func (s *Service) Sync(ctx context.Context, generation time.Time, records []SyncRecord) ([]SyncOutcome, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin registry sync: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	// Rows are locked in name order, and the Okta lock is taken only after
	// every row lock, the same order single-entry writes use.
	sorted := slices.Clone(records)
	slices.SortFunc(sorted, func(a, b SyncRecord) int { return strings.Compare(recordName(a.Data), recordName(b.Data)) })
	names := make([]string, 0, len(sorted))
	for _, record := range sorted {
		names = append(names, recordName(record.Data))
	}
	// One sync at a time: overlapping syncs with different catalogues would
	// otherwise lock shared rows in different orders and deadlock.
	q := repo.New(tx)
	if err := q.LockCatalogueSync(ctx); err != nil {
		return nil, fmt.Errorf("lock catalogue sync: %w", err)
	}
	// Postgres keeps microseconds, so compare at that precision: the build
	// that stored the generation must still sync.
	generation = generation.Truncate(time.Microsecond)
	applied, err := q.GetCatalogueSyncGeneration(ctx)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return nil, fmt.Errorf("read catalogue sync generation: %w", err)
	case generation.Before(applied.Time):
		return nil, &StaleSyncError{Generation: generation, Applied: applied.Time}
	}
	if err := q.SetCatalogueSyncGeneration(ctx, pgtype.Timestamptz{Time: generation, InfinityModifier: pgtype.Finite, Valid: true}); err != nil {
		return nil, fmt.Errorf("record catalogue sync generation: %w", err)
	}
	if err := q.MarkPromotedEntriesOverlay(ctx); err != nil {
		return nil, fmt.Errorf("mark promoted entries as overlays: %w", err)
	}
	overlays, err := q.ListPublishedOverlayRecords(ctx)
	if err != nil {
		return nil, fmt.Errorf("list published overlays: %w", err)
	}
	unavailable, err := UnavailableEntries(ctx, tx, s.secretSlots, names)
	if err != nil {
		return nil, fmt.Errorf("check code catalogue availability: %w", err)
	}
	liveOverlays := make(map[string]bool, len(overlays))
	overlayNamesByEndpoint := make(map[string][]string)
	for _, overlay := range overlays {
		liveOverlays[recordName(overlay)] = true
		remotes, err := endpointRemotes(overlay)
		if err != nil {
			return nil, fmt.Errorf("read overlay remotes: %w", err)
		}
		for _, remote := range remotes {
			var endpoint string
			if json.Unmarshal(remote["url"], &endpoint) == nil {
				if key := overlayEndpointKey(endpoint); key != "" {
					overlayNamesByEndpoint[key] = append(overlayNamesByEndpoint[key], recordName(overlay))
				}
			}
		}
	}
	outcomes := make([]SyncOutcome, 0, len(sorted))
	var written []Entry
	for _, record := range sorted {
		name := recordName(record.Data)
		keys, err := installableRemoteURLs(record.Data)
		if err != nil {
			return nil, fmt.Errorf("read code remotes for %s: %w", name, err)
		}
		if !record.Published || unavailable[name] || len(keys) == 0 {
			// Same-name sync writes in place. Leave the live row (including its
			// source and Okta mapping) untouched until code can take over.
			if liveOverlays[name] {
				outcomes = append(outcomes, SyncOutcome{Name: name, Outcome: "unchanged", Drift: nil})
				continue
			}
			if slices.ContainsFunc(keys, func(endpoint string) bool {
				return slices.ContainsFunc(overlayNamesByEndpoint[overlayEndpointKey(endpoint)], func(overlayName string) bool { return overlayName != name })
			}) {
				// Keep the replacement a draft without an Okta claim until a
				// sync can publish it and retire the overlay atomically.
				var root map[string]json.RawMessage
				var meta map[string]json.RawMessage
				if err := json.Unmarshal(record.Data, &root); err != nil {
					return nil, fmt.Errorf("read deferred entry %s: %w", name, err)
				}
				if value := root["_meta"]; len(value) > 0 {
					if err := json.Unmarshal(value, &meta); err != nil {
						return nil, fmt.Errorf("read deferred entry metadata %s: %w", name, err)
					}
					delete(meta, "com.speakeasy.ai/okta")
					if len(meta) == 0 {
						delete(root, "_meta")
					} else if root["_meta"], err = json.Marshal(meta); err != nil {
						return nil, fmt.Errorf("encode deferred entry metadata %s: %w", name, err)
					}
				}
				record.Data, err = json.Marshal(root)
				if err != nil {
					return nil, fmt.Errorf("encode deferred entry %s: %w", name, err)
				}
				record.Published = false
			}
		}
		outcome, row, err := s.syncTx(ctx, tx, record)
		if err != nil {
			return nil, fmt.Errorf("sync %s: %w", recordName(record.Data), err)
		}
		outcomes = append(outcomes, outcome)
		if outcome.Outcome != "unchanged" {
			written = append(written, row)
		}
	}
	// Release runs before the Okta lock below, keeping the row-then-Okta
	// order an icon save on a released row uses.
	released, err := q.ReleaseCodeEntries(ctx, names)
	if err != nil {
		return nil, fmt.Errorf("release entries removed from code: %w", err)
	}
	for _, name := range released {
		outcomes = append(outcomes, SyncOutcome{Name: name, Outcome: "released", Drift: nil})
	}
	// Promotion overlays are replaced by code: the same name was taken over
	// above, and a published code entry listing an overlay's endpoint
	// retires the overlay.
	urls, err := publishedCodeRemoteURLs(ctx, q, unavailable)
	if err != nil {
		return nil, err
	}
	retired, err := q.RetireOverlaysByEndpoint(ctx, urls)
	if err != nil {
		return nil, fmt.Errorf("retire overlays replaced by code: %w", err)
	}
	for _, name := range retired {
		outcomes = append(outcomes, SyncOutcome{Name: name, Outcome: "retired", Drift: nil})
	}
	// Claims are checked once every record is written, against the final
	// state, so an Okta name can move from one synced entry to another.
	for _, row := range written {
		if err := checkOktaMappingConflicts(ctx, q, row.ID, row.Data); err != nil {
			return nil, fmt.Errorf("sync %s: %w", recordName(row.Data), err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit registry sync: %w", err)
	}
	return outcomes, nil
}

// Retirement skips unavailable replacements. Republication must consider all
// published code, since credentials can be restored without another sync.
func publishedCodeRemoteURLs(ctx context.Context, q *repo.Queries, unavailable map[string]bool) ([]string, error) {
	records, err := q.ListPublishedCodeRecords(ctx)
	if err != nil {
		return nil, fmt.Errorf("list published code records: %w", err)
	}
	urls := []string{}
	for _, record := range records {
		if unavailable[recordName(record)] {
			continue
		}
		matches, err := installableRemoteURLs(record)
		if err != nil {
			return nil, fmt.Errorf("read remotes for %s: %w", recordName(record), err)
		}
		urls = append(urls, matches...)
	}
	return urls, nil
}

func installableRemoteURLs(record json.RawMessage) ([]string, error) {
	var metadata struct {
		Meta struct {
			Official struct {
				Status string `json:"status"`
			} `json:"io.modelcontextprotocol.registry/official"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(record, &metadata); err != nil {
		return nil, fmt.Errorf("read registry status: %w", err)
	}
	if metadata.Meta.Official.Status == "deleted" {
		return nil, nil
	}
	remotes, err := endpointRemotes(record)
	if err != nil {
		return nil, err
	}
	var urls []string
	for _, remote := range remotes {
		// The catalogue Add flow only offers HTTPS streamable-http remotes.
		var transport, endpoint string
		if json.Unmarshal(remote["type"], &transport) == nil && transport == "streamable-http" &&
			json.Unmarshal(remote["url"], &endpoint) == nil && strings.HasPrefix(endpoint, "https://") {
			urls = append(urls, endpoint)
		}
	}
	return urls, nil
}

// overlayEndpointKey matches the SQL retirement comparison: lower-case the
// HTTPS authority, drop the default port and preserve the path and query.
func overlayEndpointKey(endpoint string) string {
	const scheme = "https://"
	if !strings.HasPrefix(strings.ToLower(endpoint), scheme) {
		return ""
	}
	rest := endpoint[len(scheme):]
	i := strings.IndexAny(rest, "/?#")
	if i < 0 {
		i = len(rest)
	}
	return strings.TrimSuffix(strings.ToLower(rest[:i]), ":443") + rest[i:]
}

// StaleSyncError is returned by Sync for a catalogue older than the last one
// synced.
type StaleSyncError struct {
	// Generation is the refused sync's generation.
	Generation time.Time
	// Applied is the generation of the last catalogue synced.
	Applied time.Time
}

func (e *StaleSyncError) Error() string {
	return fmt.Sprintf("catalogue generation %s is older than the synced generation %s", e.Generation.Format(time.RFC3339Nano), e.Applied.Format(time.RFC3339Nano))
}

// syncTx writes one record without checking Okta claims; Sync checks them
// for the whole batch afterwards. It returns the written row.
func (s *Service) syncTx(ctx context.Context, tx pgx.Tx, record SyncRecord) (SyncOutcome, Entry, error) {
	name := recordName(record.Data)
	if name == "" {
		return SyncOutcome{}, Entry{}, &InvalidError{Issues: []Issue{{Path: "/server/name", Message: "name is required"}}}
	}
	q := repo.New(tx)
	found, err := entry(q.GetEntryByName(ctx, name))
	switch {
	case errors.Is(err, ErrNotFound):
		created, err := s.insertTx(ctx, tx, record.Data, record.Published, SourceCode)
		if err != nil {
			return SyncOutcome{}, Entry{}, err
		}
		return SyncOutcome{Name: name, Outcome: "created", Drift: nil}, created, nil
	case err != nil:
		return SyncOutcome{}, Entry{}, fmt.Errorf("look up registry entry: %w", err)
	}
	old, err := entry(q.LockEntry(ctx, found.ID))
	if err != nil {
		return SyncOutcome{}, Entry{}, err
	}
	// Claim the row for code even when its content already matches, such as
	// an entry staff created before it was added to the catalogue.
	if err := q.SetEntrySource(ctx, repo.SetEntrySourceParams{ID: old.ID, Source: SourceCode}); err != nil {
		return SyncOutcome{}, Entry{}, fmt.Errorf("mark registry entry as code: %w", err)
	}
	old.Source = SourceCode
	if issues := s.validator.Validate(record.Data); len(issues) > 0 {
		return SyncOutcome{}, Entry{}, &InvalidError{Issues: issues}
	}
	authored, err := s.canonicalIcons(ctx, q, record.Data)
	if err != nil {
		return SyncOutcome{}, Entry{}, err
	}
	carried, err := carryForward(old.Data, authored, record.KeepServerIcons, record.ClearIcons)
	if err != nil {
		return SyncOutcome{}, Entry{}, err
	}
	// Only a first publication gets a timestamp, matching the column: a
	// legacy published row without one keeps none rather than gaining a new
	// one on every sync.
	publishedAt := old.PublishedAt
	if record.Published && !old.Published && publishedAt.IsZero() {
		publishedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	// Check what will be stored, including its stored size: SetEntryPublished
	// skips its size guard when unpublishing. Stored icons that would make
	// the record invalid or too large are dropped rather than blocking the
	// sync.
	var data json.RawMessage
	var rejected error
	for _, candidate := range []json.RawMessage{carried, authored} {
		if data, err = canonicalMetadata(candidate, old.PublishedAt, publishedAt); err != nil {
			return SyncOutcome{}, Entry{}, err
		}
		if issues := s.validator.ValidateStored(data); len(issues) > 0 {
			rejected = &InvalidError{Issues: issues}
			continue
		}
		size, err := q.SerializedRegistryRecordBytes(ctx, data)
		if err != nil {
			return SyncOutcome{}, Entry{}, fmt.Errorf("measure synced record: %w", err)
		}
		if size > StoredRecordByteLimit {
			rejected = storedSizeError()
			continue
		}
		rejected = nil
		break
	}
	if rejected != nil {
		return SyncOutcome{}, Entry{}, rejected
	}
	drift := recordDrift(old.Data, data)
	if old.Published != record.Published {
		drift = append([]string{"published"}, drift...)
	}
	if len(drift) == 0 {
		return SyncOutcome{Name: name, Outcome: "unchanged", Drift: nil}, old, nil
	}
	row, err := entry(q.SetEntryPublished(ctx, repo.SetEntryPublishedParams{
		ID:        old.ID,
		Published: record.Published,
		Data:      data,
		PublishedAt: pgtype.Timestamptz{
			Time:             publishedAt,
			InfinityModifier: pgtype.Finite,
			Valid:            !publishedAt.IsZero(),
		},
		StoredRecordLimit: StoredRecordByteLimit,
	}))
	if errors.Is(err, ErrNotFound) {
		// The update's size guard matched no row.
		return SyncOutcome{}, Entry{}, storedSizeError()
	}
	if err != nil {
		return SyncOutcome{}, Entry{}, err
	}
	return SyncOutcome{Name: name, Outcome: "updated", Drift: drift}, row, nil
}

// carryForward keeps stored curated icons unless code replaces or explicitly
// clears the slot. When keepServerIcons is set and the record has none, it
// also keeps server.icons.
func carryForward(old, updated json.RawMessage, keepServerIcons bool, clearIcons CatalogIconClears) (json.RawMessage, error) {
	var oldRoot, oldMeta, oldServer map[string]json.RawMessage
	if json.Unmarshal(old, &oldRoot) != nil {
		// An undecodable stored record has nothing worth keeping.
		return updated, nil
	}
	_ = json.Unmarshal(oldRoot["_meta"], &oldMeta)
	_ = json.Unmarshal(oldRoot["server"], &oldServer)
	storedIcons, hasCatalogIcons := oldMeta[IconsNamespace]
	keepCatalogIcons := hasCatalogIcons && (!clearIcons.Light || !clearIcons.Dark)
	storedServerIcons := oldServer["icons"]
	hasServerIcons := nonEmptyList(storedServerIcons)
	if !keepCatalogIcons && (!keepServerIcons || !hasServerIcons) {
		return updated, nil
	}
	var root, meta, server map[string]json.RawMessage
	if err := json.Unmarshal(updated, &root); err != nil {
		return nil, fmt.Errorf("decode synced record: %w", err)
	}
	if keepCatalogIcons {
		if raw := root["_meta"]; len(raw) > 0 {
			if err := json.Unmarshal(raw, &meta); err != nil {
				return nil, fmt.Errorf("decode synced metadata: %w", err)
			}
		}
		carried := storedIcons
		if authored, ok := meta[IconsNamespace]; ok || clearIcons.Light || clearIcons.Dark {
			merged, err := mergeCatalogIcons(authored, storedIcons, clearIcons)
			if err != nil {
				return nil, err
			}
			carried = merged
		}
		if carried != nil {
			if meta == nil {
				meta = map[string]json.RawMessage{}
			}
			meta[IconsNamespace] = carried
			encoded, err := json.Marshal(meta)
			if err != nil {
				return nil, fmt.Errorf("encode synced metadata: %w", err)
			}
			root["_meta"] = encoded
		}
	}
	if keepServerIcons && hasServerIcons {
		if err := json.Unmarshal(root["server"], &server); err != nil {
			return nil, fmt.Errorf("decode synced server: %w", err)
		}
		if !nonEmptyList(server["icons"]) {
			server["icons"] = storedServerIcons
			encoded, err := json.Marshal(server)
			if err != nil {
				return nil, fmt.Errorf("encode synced server: %w", err)
			}
			root["server"] = encoded
		}
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, fmt.Errorf("encode synced record: %w", err)
	}
	return out, nil
}

// mergeCatalogIcons fills unset, uncleared slots from stored. A stored
// value that does not decode contributes nothing.
func mergeCatalogIcons(authored, stored json.RawMessage, clearIcons CatalogIconClears) (json.RawMessage, error) {
	var icons, previous CatalogIcons
	if len(authored) > 0 {
		if err := json.Unmarshal(authored, &icons); err != nil {
			return nil, fmt.Errorf("decode synced catalog icons: %w", err)
		}
	}
	if json.Unmarshal(stored, &previous) != nil {
		return authored, nil
	}
	if icons.Default == nil && !clearIcons.Light {
		icons.Default = previous.Default
	}
	if icons.Dark == nil && !clearIcons.Dark {
		icons.Dark = previous.Dark
	}
	if icons.Default == nil && icons.Dark == nil {
		return nil, nil
	}
	out, err := json.Marshal(icons)
	if err != nil {
		return nil, fmt.Errorf("encode synced catalog icons: %w", err)
	}
	return out, nil
}

// recordDrift names the server fields and metadata namespaces that differ
// between two records. It compares values, not bytes, so key order and
// whitespace never count as drift.
func recordDrift(old, updated json.RawMessage) []string {
	var a, b map[string]json.RawMessage
	if json.Unmarshal(old, &a) != nil || json.Unmarshal(updated, &b) != nil {
		return []string{"record"}
	}
	var drift []string
	for _, part := range []string{"server", "_meta"} {
		x, xok := objectOrAbsent(a[part])
		y, yok := objectOrAbsent(b[part])
		if !xok || !yok {
			// A malformed container, such as "_meta": null, has no members
			// to compare.
			if !equalJSON(a[part], b[part]) {
				drift = append(drift, part)
			}
			continue
		}
		for _, key := range unionKeys(x, y) {
			if !equalJSON(x[key], y[key]) {
				drift = appendLabel(drift, part, key)
			}
		}
	}
	for _, key := range unionKeys(a, b) {
		if key == "server" || key == "_meta" {
			continue
		}
		if !equalJSON(a[key], b[key]) {
			drift = appendLabel(drift, "", key)
		}
	}
	return drift
}

// driftLabels are the record keys drift may name. Any other key is
// submitted data, so it is reported only as "<other>" to keep it out of
// logs, which also bounds the list.
var driftLabels = map[string][]string{
	"":       {"$schema"},
	"server": {"$schema", "name", "title", "description", "version", "websiteUrl", "repository", "icons", "remotes", "packages"},
	"_meta":  {"com.speakeasy.ai/catalog", OktaNamespace, IconsNamespace, publicationNamespace},
}

func appendLabel(drift []string, part, key string) []string {
	if !slices.Contains(driftLabels[part], key) {
		key = "<other>"
	}
	label := key
	if part != "" {
		label = part + "." + key
	}
	if slices.Contains(drift, label) {
		return drift
	}
	return append(drift, label)
}

// objectOrAbsent decodes a JSON object; an absent value is an empty object.
// ok is false for any other value, including null.
func objectOrAbsent(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(raw) == 0 {
		return nil, true
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, false
	}
	return obj, true
}

func nonEmptyList(raw json.RawMessage) bool {
	var items []json.RawMessage
	return json.Unmarshal(raw, &items) == nil && len(items) > 0
}

func unionKeys(a, b map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(a)+len(b))
	for key := range a {
		keys = append(keys, key)
	}
	for key := range b {
		if _, ok := a[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}
