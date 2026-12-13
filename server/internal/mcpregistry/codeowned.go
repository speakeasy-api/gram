package mcpregistry

import (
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

// CheckWritableIcons keeps a published overlay's icons editable until sync
// actually replaces it. Its reserved name still blocks other staff writes.
func (s *Service) CheckWritableIcons(e Entry) error {
	if e.Source == SourceOverlay && e.Published {
		return nil
	}
	return s.CheckWritableEntry(e)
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
