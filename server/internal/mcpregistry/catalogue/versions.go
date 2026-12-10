package catalogue

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// EntryVersion is one version of a code catalogue entry, as the repository
// defines it. Only an entry's default version is synced to the registry
// database, so historical versions are read from here.
type EntryVersion struct {
	// Name is the entry's server name.
	Name string
	// Version is the version string, e.g. "1.0.0".
	Version string
	// Default reports whether new installations use this version.
	Default bool
	// Record is the version file's MCP Registry ServerResponse record as
	// authored. It has not been through the seed, so it carries no stored
	// icons or registry metadata.
	Record json.RawMessage
	// Remotes are the version's server endpoints.
	Remotes []Remote

	fields consequential
}

// AuthChanges names the sign-in fields that differ between v and other. An
// installation can move between two versions without signing in again only
// when there are none.
func (v EntryVersion) AuthChanges(other EntryVersion) []string {
	return v.fields.authChanges(other.fields)
}

// LookupVersion returns one version of an entry from the embedded catalogue.
// ok is false when the catalogue has no entry with that name, or the entry
// has no such version.
func LookupVersion(name, version string) (v EntryVersion, ok bool, err error) {
	entries, err := Load()
	if err != nil {
		return EntryVersion{}, false, fmt.Errorf("load catalogue: %w", err)
	}
	return FindVersion(entries, name, version)
}

// FindVersion is LookupVersion over an already loaded catalogue.
func FindVersion(entries []Entry, name, version string) (v EntryVersion, ok bool, err error) {
	for _, e := range entries {
		if e.Name != name {
			continue
		}
		raw, found := e.Versions[version]
		if !found {
			return v, false, nil
		}
		v, err = newVersion(e, version, raw)
		if err != nil {
			return v, false, err
		}
		return v, true, nil
	}
	return v, false, nil
}

func newVersion(e Entry, version string, raw json.RawMessage) (EntryVersion, error) {
	fields, err := readConsequential(raw)
	if err != nil {
		return EntryVersion{}, fmt.Errorf("%s %s: %w", e.Name, version, err)
	}
	var items []map[string]json.RawMessage
	if len(fields.remotes) > 0 {
		if err := json.Unmarshal(fields.remotes, &items); err != nil {
			return EntryVersion{}, fmt.Errorf("%s %s: decode remotes: %w", e.Name, version, err)
		}
	}
	remotes := make([]Remote, 0, len(items))
	for _, remote := range items {
		remotes = append(remotes, Remote{Type: stringField(remote, "type"), URL: stringField(remote, "url"), Headers: bytes.Clone(remote["headers"])})
	}
	return EntryVersion{
		Name:    e.Name,
		Version: version,
		Default: version == e.DefaultVersion,
		// A copy, so a caller can't change the cached catalogue.
		Record:  bytes.Clone(raw),
		Remotes: remotes,
		fields:  fields,
	}, nil
}
