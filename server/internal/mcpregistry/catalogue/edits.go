package catalogue

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

// consequentialAuthFields are the catalog metadata fields that decide how an
// installation signs in. Changing one changes what an existing installation
// should do, so it needs a new version.
var consequentialAuthFields = []string{"supportsDcr", "supportsCimd", "authSetup", "authDiscoveryStatus"}

// CheckEdits compares the version files in head with the same files in base,
// both rooted at the entries directory, and reports every consequential
// change made in place: server.remotes or an auth field in
// _meta."com.speakeasy.ai/catalog". Installations are created from a
// version, so those changes go in a new version file with defaultVersion
// moved to it. Files that only exist in one tree are not compared, and the
// rest of each file may change freely. Both trees are read as raw files, so
// a structurally invalid head is left to LoadFS to report.
func CheckEdits(base, head fs.FS) ([]error, error) {
	baseFiles, err := versionFiles(base)
	if err != nil {
		return nil, fmt.Errorf("read base catalogue: %w", err)
	}
	headFiles, err := versionFiles(head)
	if err != nil {
		return nil, fmt.Errorf("read catalogue: %w", err)
	}
	inBase := map[string]bool{}
	for _, p := range baseFiles {
		inBase[p] = true
	}
	var problems []error
	for _, p := range headFiles {
		if !inBase[p] {
			continue
		}
		before, err := fs.ReadFile(base, p)
		if err != nil {
			return nil, fmt.Errorf("read base %s: %w", p, err)
		}
		after, err := fs.ReadFile(head, p)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", p, err)
		}
		changed, err := consequentialChanges(before, after)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", p, err))
			continue
		}
		if len(changed) > 0 {
			problems = append(problems, fmt.Errorf("%s: %s changed in place; add a new version file with these changes and move defaultVersion to it, keeping this file as it was", p, strings.Join(changed, ", ")))
		}
	}
	return problems, nil
}

// versionFiles lists every <entry>/versions/<version>.json path, sorted.
// A missing root means an empty catalogue.
func versionFiles(fsys fs.FS) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == "." && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if !d.IsDir() && path.Base(path.Dir(p)) == versionsDir && path.Ext(p) == ".json" {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk catalogue: %w", err)
	}
	sort.Strings(files)
	return files, nil
}

// consequentialChanges names the consequential fields that differ between
// two records. Formatting and key order do not count as changes.
func consequentialChanges(before, after []byte) ([]string, error) {
	a, err := readConsequential(before)
	if err != nil {
		return nil, fmt.Errorf("base version: %w", err)
	}
	b, err := readConsequential(after)
	if err != nil {
		return nil, err
	}
	var changed []string
	if !sameJSON(a.remotes, b.remotes) {
		changed = append(changed, "server.remotes")
	}
	return append(changed, a.authChanges(b)...), nil
}

// consequential holds the raw fields of a version record that an
// installation depends on: its server URLs and how it signs in.
type consequential struct {
	remotes []byte
	auth    map[string][]byte
}

func readConsequential(data []byte) (consequential, error) {
	root, err := object(data)
	if err != nil {
		return consequential{}, fmt.Errorf("decode record: %w", err)
	}
	server, err := object(root["server"])
	if err != nil {
		return consequential{}, fmt.Errorf("decode server: %w", err)
	}
	meta, err := object(root["_meta"])
	if err != nil {
		return consequential{}, fmt.Errorf("decode _meta: %w", err)
	}
	catalog, err := object(meta[catalogNamespace])
	if err != nil {
		return consequential{}, fmt.Errorf("decode _meta.%q: %w", catalogNamespace, err)
	}
	auth := map[string][]byte{}
	for _, key := range consequentialAuthFields {
		auth[key] = catalog[key]
	}
	return consequential{remotes: server["remotes"], auth: auth}, nil
}

// authChanges names the auth fields that differ from other.
func (c consequential) authChanges(other consequential) []string {
	var changed []string
	for _, key := range consequentialAuthFields {
		if !sameJSON(c.auth[key], other.auth[key]) {
			changed = append(changed, key)
		}
	}
	return changed
}

// sameJSON is jsonEqual that also treats two absent values as equal.
func sameJSON(a, b []byte) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	return jsonEqual(a, b)
}
