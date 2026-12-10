package mcpregistry

import (
	"encoding/json"
	"fmt"
)

// CodeOwnedError rejects a registry write to an entry whose source of truth
// is the code catalogue. Every deploy replaces such an entry with the
// repository's copy, so an edit made here would be lost.
type CodeOwnedError struct {
	Name string
}

func (e *CodeOwnedError) Error() string {
	return fmt.Sprintf("%s is managed in code: change server/internal/mcpregistry/catalogue/entries/%s in the repository instead; the next deploy applies it", e.Name, e.Name)
}

// WithCodeOwned makes the service refuse to create, edit, publish or
// unpublish entries whose server name owned reports as code-owned. Sync is
// exempt: it is how code changes reach the registry. Call at startup only.
func (s *Service) WithCodeOwned(owned func(name string) bool) *Service {
	s.codeOwned = owned
	return s
}

// CheckWritable returns a *CodeOwnedError when the named entry is owned by
// the code catalogue.
func (s *Service) CheckWritable(name string) error {
	if s.codeOwned != nil && name != "" && s.codeOwned(name) {
		return &CodeOwnedError{Name: name}
	}
	return nil
}

// CheckWritableEntry is CheckWritable for a stored entry. It also refuses an
// entry the last sync marked as code's, so ownership holds in a build whose
// embedded catalogue differs from the one that synced, such as an admin pod
// rolled out before the worker.
func (s *Service) CheckWritableEntry(e Entry) error {
	if e.Source == SourceCode {
		return &CodeOwnedError{Name: recordName(e.Data)}
	}
	return s.CheckWritable(recordName(e.Data))
}

// onlyCatalogIconsDiffer reports whether two records are equal once
// _meta."com.speakeasy.ai/icons" is removed from both. When neither has
// catalog icons, the records must match exactly, so dropping an empty _meta
// is not mistaken for an icon change. Records that cannot be decoded never
// qualify.
func onlyCatalogIconsDiffer(old, updated json.RawMessage) bool {
	a, iconsA, okA := withoutCatalogIcons(old)
	b, iconsB, okB := withoutCatalogIcons(updated)
	if !okA || !okB {
		return false
	}
	if !iconsA && !iconsB {
		return equalJSON(old, updated)
	}
	return equalJSON(a, b)
}

// withoutCatalogIcons removes the catalog icons, and a _meta left empty by
// that, so adding the first icon or removing the last one compares equal.
// It also reports whether the record had catalog icons.
func withoutCatalogIcons(raw json.RawMessage) (json.RawMessage, bool, bool) {
	var root map[string]json.RawMessage
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return nil, false, false
	}
	hadIcons := false
	if rawMeta, ok := root["_meta"]; ok {
		var meta map[string]json.RawMessage
		if json.Unmarshal(rawMeta, &meta) != nil || meta == nil {
			return nil, false, false
		}
		_, hadIcons = meta[IconsNamespace]
		delete(meta, IconsNamespace)
		if len(meta) == 0 {
			delete(root, "_meta")
		} else {
			encoded, err := json.Marshal(meta)
			if err != nil {
				return nil, false, false
			}
			root["_meta"] = encoded
		}
	}
	out, err := json.Marshal(root)
	if err != nil {
		return nil, false, false
	}
	return out, hadIcons, true
}
