package remotemcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	mcpregistryrepo "github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
)

// CatalogueOrigin is the catalogue entry version a remote MCP server was
// installed from, as stored in remote_mcp_servers. Both fields are null when
// none is recorded.
type CatalogueOrigin struct {
	Specifier pgtype.Text
	Version   pgtype.Text
}

func noCatalogueOrigin() CatalogueOrigin {
	return CatalogueOrigin{Specifier: pgtype.Text{String: "", Valid: false}, Version: pgtype.Text{String: "", Valid: false}}
}

// ResolveCatalogueOrigin checks the entry and version an install names. They
// are recorded only when they name a version in Speakeasy's code catalogue
// and installURL is one of that version's remotes: installs from other
// registries, from staff-created entries, from a different release of the
// entry, or from a templated remote still succeed and record nothing. Every
// path that creates a remote MCP server from a catalogue entry records its
// origin through this.
//
// A published promotion overlay still serves its listed endpoints when a
// same-name code entry is staged. Installs of those endpoints record no code
// origin and do not require the staged entry's secrets. Other installs that
// match a code version still fail if its required secrets are missing.
func ResolveCatalogueOrigin(ctx context.Context, db mcpregistryrepo.DBTX, specifier, version *string, installURL string) (CatalogueOrigin, error) {
	return resolveCatalogueOrigin(ctx, db, catalogue.EntrySecretSlots, specifier, version, installURL)
}

func resolveCatalogueOrigin(ctx context.Context, db mcpregistryrepo.DBTX, secretSlots func(name string) ([]mcpregistry.SecretSlot, error), specifier, version *string, installURL string) (CatalogueOrigin, error) {
	if specifier == nil && version == nil {
		return noCatalogueOrigin(), nil
	}
	if specifier == nil || version == nil || strings.TrimSpace(*specifier) == "" || strings.TrimSpace(*version) == "" {
		return noCatalogueOrigin(), oops.E(oops.CodeBadRequest, nil, "registry_specifier and registry_version must be sent together")
	}
	v, ok, err := catalogue.LookupVersion(*specifier, *version)
	if err != nil {
		return noCatalogueOrigin(), oops.E(oops.CodeUnexpected, err, "look up catalogue version")
	}
	if !ok || !versionListsURL(v, installURL) {
		return noCatalogueOrigin(), nil
	}
	// Check the currently published row by name, not by code version. The
	// version in the install request only identifies a possible code origin.
	row, err := mcpregistryrepo.New(db).DiscoverVersion(ctx, mcpregistryrepo.DiscoverVersionParams{
		Name:           v.Name,
		IncludeDeleted: false,
		Version:        "latest",
	})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return noCatalogueOrigin(), oops.E(oops.CodeUnexpected, err, "look up published catalogue entry")
	}
	if err == nil && row.Source == mcpregistry.SourceOverlay && overlayListsInstallURL(row.Data, installURL) {
		return noCatalogueOrigin(), nil
	}
	slots, err := secretSlots(v.Name)
	if err != nil {
		return noCatalogueOrigin(), oops.E(oops.CodeUnexpected, err, "look up catalogue secret slots")
	}
	missing, err := mcpregistry.MissingRequiredSecrets(ctx, db, slots)
	if err != nil {
		return noCatalogueOrigin(), oops.E(oops.CodeUnexpected, err, "check catalogue secrets")
	}
	if len(missing) > 0 {
		return noCatalogueOrigin(), oops.E(oops.CodeConflict, nil, "%s isn't available yet: Speakeasy hasn't finished setting it up in this environment", v.Name)
	}
	return CatalogueOrigin{
		Specifier: pgtype.Text{String: v.Name, Valid: true},
		Version:   pgtype.Text{String: v.Version, Valid: true},
	}, nil
}

// An overlay only covers the URLs it advertises. Read the exact JSON keys
// used by the registry so other fields cannot shadow the endpoint list.
func overlayListsInstallURL(data []byte, installURL string) bool {
	var record, server map[string]json.RawMessage
	var remotes []map[string]json.RawMessage
	if json.Unmarshal(data, &record) != nil || json.Unmarshal(record["server"], &server) != nil || json.Unmarshal(server["remotes"], &remotes) != nil {
		return false
	}
	for _, remote := range remotes {
		var endpoint string
		if json.Unmarshal(remote["url"], &endpoint) == nil && endpoint == installURL && !strings.Contains(endpoint, "{") {
			return true
		}
	}
	return false
}

// versionListsURL reports whether u is one of v's untemplated remotes.
// Templated remotes need per-install values, so they never match.
func versionListsURL(v catalogue.EntryVersion, u string) bool {
	key := normalizeRemoteURL(u)
	if key == "" {
		return false
	}
	for _, remote := range v.Remotes {
		if !strings.Contains(remote.URL, "{") && normalizeRemoteURL(remote.URL) == key {
			return true
		}
	}
	return false
}

// remoteOrigin is one catalogue entry version that lists a remote URL.
type remoteOrigin struct {
	name    string
	version string
}

// RecordedOrigin is one server the backfill recorded.
type RecordedOrigin struct {
	ServerID  uuid.UUID
	Specifier string
	Version   string
}

// CatalogueOriginReport counts what a catalogue origin backfill found.
type CatalogueOriginReport struct {
	// Matched is the servers whose URL matched a remote of exactly one entry
	// version: recorded on apply, would be recorded on a dry run.
	Matched int
	// Unmatched is the servers whose URL matched no entry.
	Unmatched int
	// Ambiguous is the servers whose URL is a remote of more than one entry
	// or version. They are left unrecorded rather than guessed.
	Ambiguous int
	// Changed is the matched servers an apply skipped because their URL,
	// origin or deletion changed after the scan.
	Changed int
	// Recorded is the servers an apply wrote.
	Recorded int
}

// BackfillCatalogueOrigins records the catalogue entry and version of servers
// installed before installs recorded one, by matching each server's URL
// against the remotes of every entry version. The origin is inferred from
// the server's current URL. Servers with any origin field set are never
// changed, so it can be run again safely. Without apply it only counts.
//
// onRecorded is called as soon as each write commits, so the caller can keep
// a record for recovery. If it fails, the backfill stops.
func BackfillCatalogueOrigins(ctx context.Context, db repo.DBTX, entries []catalogue.Entry, apply bool, onRecorded func(RecordedOrigin) error) (CatalogueOriginReport, error) {
	var report CatalogueOriginReport
	byURL, err := remotesByURL(entries)
	if err != nil {
		return report, err
	}
	q := repo.New(db)
	servers, err := q.ListServersWithoutCatalogueOrigin(ctx)
	if err != nil {
		return report, fmt.Errorf("list servers: %w", err)
	}
	for _, server := range servers {
		origins, found := byURL[normalizeRemoteURL(server.Url)]
		switch {
		case !found:
			report.Unmatched++
			continue
		case len(origins) > 1:
			report.Ambiguous++
			continue
		}
		report.Matched++
		if !apply {
			continue
		}
		// The update rechecks the scanned URL and that no origin is
		// recorded, so a server changed or deleted since the scan is skipped.
		written, err := q.SetServerCatalogueOrigin(ctx, repo.SetServerCatalogueOriginParams{
			ID:                server.ID,
			Url:               server.Url,
			RegistrySpecifier: pgtype.Text{String: origins[0].name, Valid: true},
			RegistryVersion:   pgtype.Text{String: origins[0].version, Valid: true},
		})
		if err != nil {
			return report, fmt.Errorf("record origin of %s: %w", server.ID, err)
		}
		if written == 0 {
			report.Changed++
			continue
		}
		report.Recorded++
		if err := onRecorded(RecordedOrigin{ServerID: server.ID, Specifier: origins[0].name, Version: origins[0].version}); err != nil {
			return report, fmt.Errorf("keep recovery record for %s: %w", server.ID, err)
		}
	}
	return report, nil
}

// remotesByURL maps each remote URL to the entry versions that list it.
// Templated remotes need per-install values, so the backfill skips them.
func remotesByURL(entries []catalogue.Entry) (map[string][]remoteOrigin, error) {
	byURL := map[string][]remoteOrigin{}
	for _, e := range entries {
		for _, version := range slices.Sorted(maps.Keys(e.Versions)) {
			v, ok, err := catalogue.FindVersion(entries, e.Name, version)
			if err != nil {
				return nil, fmt.Errorf("read catalogue: %w", err)
			}
			if !ok {
				continue
			}
			origin := remoteOrigin{name: e.Name, version: version}
			for _, remote := range v.Remotes {
				key := normalizeRemoteURL(remote.URL)
				if key == "" || strings.Contains(remote.URL, "{") || slices.Contains(byURL[key], origin) {
					continue
				}
				byURL[key] = append(byURL[key], origin)
			}
		}
	}
	return byURL, nil
}

var percentEscape = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

// normalizeRemoteURL ignores the differences that do not change where a URL
// points: scheme and host case, the hex case of percent escapes, and one
// literal trailing slash on the path. Everything else is kept: escaped bytes
// stay escaped, so %2F is not a path delimiter, an empty query is not an
// absent one, and fragments are compared as written.
func normalizeRemoteURL(raw string) string {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" {
		return ""
	}
	path := percentEscape.ReplaceAllStringFunc(parsed.EscapedPath(), strings.ToUpper)
	path = strings.TrimSuffix(path, "/")
	key := strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host) + path
	if parsed.RawQuery != "" || parsed.ForceQuery {
		key += "?" + parsed.RawQuery
	}
	if parsed.Fragment != "" {
		key += "#" + parsed.EscapedFragment()
	}
	return key
}
