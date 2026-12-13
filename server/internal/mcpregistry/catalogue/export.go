package catalogue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
)

// ExportRecord is one registry entry read from an environment.
type ExportRecord struct {
	// Name is the entry's server name as the environment reports it.
	Name string
	// Published is the entry's publication state in that environment.
	Published bool
	// Data is the stored registry record.
	Data json.RawMessage
	// Promoted marks entries published by catalogue promotion. They can
	// carry details from a customer's deployment, so they stay database
	// overlay entries unless staff review and explicitly convert them.
	Promoted bool
}

// decodeIconSlots reads the icons namespace of a record's _meta, keyed by the
// icon file each slot is exported to. Each slot is decoded on its own, so a
// malformed slot does not hide a valid sibling. Problems name the file.
func decodeIconSlots(raw json.RawMessage) (map[string]*mcpregistry.CatalogIcon, []string) {
	icons := map[string]*mcpregistry.CatalogIcon{}
	slots, err := object(raw)
	if err != nil {
		return icons, []string{"icons: icon metadata is not an object"}
	}
	var problems []string
	for _, s := range []struct{ slot, file string }{{"default", iconFileName}, {"dark", darkIconName}} {
		slotRaw, ok := slots[s.slot]
		// The registry reads a null slot as no icon, so the export does too.
		if !ok || string(bytes.TrimSpace(slotRaw)) == "null" {
			continue
		}
		var icon mcpregistry.CatalogIcon
		if err := json.Unmarshal(slotRaw, &icon); err != nil || icon.Src == "" {
			problems = append(problems, s.file+": icon metadata is unreadable")
			continue
		}
		icons[s.file] = &icon
	}
	return icons, problems
}

// IconFetcher returns the bytes of a stored catalogue icon. Its errors are
// printed in the export report, so they must not contain the URL.
type IconFetcher func(ctx context.Context, icon mcpregistry.CatalogIcon) ([]byte, error)

// ExportOptions control Export.
type ExportOptions struct {
	// Convert names promoted entries to write anyway, after staff have
	// reviewed them for customer details.
	Convert []string
	// FetchIcon reads stored icons. Nil reports every stored icon as
	// missing.
	FetchIcon IconFetcher
	// FetchServerIcon reads platform-hosted PNGs listed in server.icons.
	// Nil reports each one as missing.
	FetchServerIcon IconFetcher
	// Validator applies the registry contract to the exported tree.
	Validator RecordValidator
}

// ExportReport describes what Export did.
type ExportReport struct {
	// Written are the entries with at least one file written.
	Written []string
	// Unchanged are entries whose files already match the environment.
	Unchanged []string
	// Promoted are promoted entries left out, to stay as overlay entries.
	Promoted []string
	// Refused are entries left out because they could expose private
	// details, each as "name: reason". Reasons name fields, never values.
	Refused []string
	// Failed are entries left out because they cannot be represented as
	// catalogue files, each as "name: reason".
	Failed []string
	// MissingIcons are stored icons that were not exported, each as
	// "name: file: reason". The rest of the entry is still written.
	MissingIcons []string
	// Warnings need a reviewer's attention but did not stop an entry.
	Warnings []string
	// Invalid are validation errors in the resulting catalogue. The files
	// stay on disk so staff can fix them before committing.
	Invalid []error
}

// Incomplete reports whether any entry was refused or failed, a stored icon
// is missing, or the resulting catalogue is invalid.
func (r ExportReport) Incomplete() bool {
	return len(r.Refused) > 0 || len(r.Failed) > 0 || len(r.MissingIcons) > 0 || len(r.Invalid) > 0
}

// entryNamePattern is the registry's server name pattern. Names become
// directory paths, so they are checked before any file is planned.
var entryNamePattern = regexp.MustCompile(`^[a-zA-Z0-9.-]+/[a-zA-Z0-9._-]+$`)

// plannedFile is one file Export will write, by path inside the entries
// directory.
type plannedFile struct {
	path string
	data []byte
}

// Export writes records into dir as catalogue entries and validates the
// result. dir is the entries directory; writes cannot leave it.
//
// Existing entries are updated in place: their secret declarations, icon
// clears, other versions and icons the export does not replace are kept.
// Files whose content already matches are not rewritten. Every planned path
// is checked for case-only collisions before anything is written, version
// files and icons precede entry.json, and each file is replaced atomically.
func Export(ctx context.Context, dir string, records []ExportRecord, opts ExportOptions) (ExportReport, error) {
	var report ExportReport
	if opts.Validator == nil {
		return report, errors.New("export: a record validator is required")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return report, fmt.Errorf("open entries directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	existing, err := LoadFS(root.FS())
	if err != nil {
		return report, fmt.Errorf("read existing entries in %s: %w", dir, err)
	}
	prior := make(map[string]Entry, len(existing))
	for _, e := range existing {
		prior[e.Name] = e
	}
	existingPaths, err := listFiles(root.FS())
	if err != nil {
		return report, err
	}

	convert := map[string]bool{}
	for _, name := range opts.Convert {
		convert[name] = true
	}
	sorted := append([]ExportRecord(nil), records...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	type entryPlan struct {
		name  string
		isNew bool
		files []plannedFile
	}
	var plans []entryPlan
	for _, rec := range sorted {
		if rec.Promoted && !convert[rec.Name] {
			report.Promoted = append(report.Promoted, rec.Name)
			continue
		}
		delete(convert, rec.Name)
		before, hasPrior := prior[rec.Name]
		files, missing, warnings, refusals, failure := exportFiles(ctx, rec, before, hasPrior, opts.FetchIcon, opts.FetchServerIcon)
		report.Warnings = append(report.Warnings, warnings...)
		report.MissingIcons = append(report.MissingIcons, missing...)
		switch {
		case failure != "":
			report.Failed = append(report.Failed, fmt.Sprintf("%s: %s", rec.Name, failure))
		case len(refusals) > 0:
			for _, reason := range refusals {
				report.Refused = append(report.Refused, fmt.Sprintf("%s: %s", rec.Name, reason))
			}
		case len(files) == 0 && len(missing) == 0:
			report.Unchanged = append(report.Unchanged, rec.Name)
		case len(files) == 0:
			// Not up to date: a stored icon is missing from the files.
		default:
			plans = append(plans, entryPlan{name: rec.Name, isNew: !hasPrior, files: files})
		}
	}

	// On a case-insensitive checkout, paths that differ only in case are
	// the same file, so a write could replace an authored file.
	seen := make(map[string]string, len(existingPaths))
	for _, p := range existingPaths {
		seen[strings.ToLower(p)] = p
	}
	for _, plan := range plans {
		for _, f := range plan.files {
			key := strings.ToLower(f.path)
			if other, ok := seen[key]; ok && other != f.path {
				return report, fmt.Errorf("%s would collide with %s on a case-insensitive file system; nothing was written", f.path, other)
			}
			seen[key] = f.path
		}
	}

	// An interrupted run stops before its next entry. The entry being
	// written finishes, so every entry on disk stays loadable.
	for _, plan := range plans {
		if err := ctx.Err(); err != nil {
			return report, fmt.Errorf("export interrupted after %d of %d entries: %w", len(report.Written), len(plans), err)
		}
		if err := writeEntry(root, plan.name, plan.isNew, plan.files); err != nil {
			return report, fmt.Errorf("write %s: %w", plan.name, err)
		}
		report.Written = append(report.Written, plan.name)
	}

	leftover := make([]string, 0, len(convert))
	for name := range convert {
		leftover = append(leftover, name)
	}
	sort.Strings(leftover)
	for _, name := range leftover {
		report.Warnings = append(report.Warnings, fmt.Sprintf("%s: asked to convert, but no promoted entry has that name", name))
	}

	if err := ctx.Err(); err != nil {
		return report, fmt.Errorf("export interrupted: %w", err)
	}
	entries, err := LoadFS(root.FS())
	if err != nil {
		report.Invalid = []error{err}
		return report, nil
	}
	report.Invalid = Validate(entries, opts.Validator)
	return report, nil
}

// exportFiles plans the files for one record, version and icons first and
// entry.json last. Missing lists stored icons that could not be exported. A
// failure means the record cannot be represented as catalogue files;
// refusals mean it could expose private details. Either way nothing is
// planned.
func exportFiles(ctx context.Context, rec ExportRecord, before Entry, hasPrior bool, fetch, fetchServer IconFetcher) (files []plannedFile, missing, warnings, refusals []string, failure string) {
	if !entryNamePattern.MatchString(rec.Name) || strings.HasPrefix(rec.Name, ".") || strings.Contains(rec.Name, "./") || strings.HasSuffix(rec.Name, ".") {
		return nil, nil, nil, nil, "name is not a valid server name"
	}
	root, err := object(rec.Data)
	if err != nil || root == nil {
		return nil, nil, nil, nil, "record is not a JSON object"
	}
	server, err := object(root["server"])
	if err != nil || server == nil {
		return nil, nil, nil, nil, "record has no server object"
	}
	if got := stringField(server, "name"); got != rec.Name {
		return nil, nil, nil, nil, "server.name does not match the entry name"
	}
	version := stringField(server, "version")
	if !versionPattern.MatchString(version) {
		return nil, nil, nil, nil, "server.version cannot be used as a file name; versions are at most 128 letters, digits, '.', '_', '+' or '-'"
	}
	if refusals := checkRecordPrivacy(rec.Data); len(refusals) > 0 {
		return nil, nil, nil, refusals, ""
	}
	meta, err := object(root["_meta"])
	if err != nil {
		return nil, nil, nil, nil, "_meta is not an object"
	}

	icons, problems := decodeIconSlots(meta[mcpregistry.IconsNamespace])
	for _, problem := range problems {
		missing = append(missing, rec.Name+": "+problem)
	}
	serverIconData, iconsChanged, problems, failure := exportServerIcons(ctx, server, fetchServer)
	if failure != "" {
		return nil, nil, nil, nil, failure
	}
	for _, problem := range problems {
		missing = append(missing, rec.Name+": "+problem)
	}
	if iconsChanged {
		encoded, err := encodeObject(server, "name")
		if err != nil {
			return nil, nil, nil, nil, err.Error()
		}
		root["server"] = encoded
	}
	for _, ns := range backendOwnedNamespaces {
		delete(meta, ns)
	}
	if len(meta) == 0 {
		delete(root, "_meta")
	} else {
		encoded, err := encodeObject(meta)
		if err != nil {
			return nil, nil, nil, nil, err.Error()
		}
		root["_meta"] = encoded
	}
	record, err := encodeObject(root, "server", "_meta")
	if err != nil {
		return nil, nil, nil, nil, err.Error()
	}
	// Asset IDs are per environment and must not reach the repository.
	if isPlatformImage(record) {
		return nil, nil, nil, nil, "record references a platform-hosted image outside server.icons"
	}

	old, hadVersion := before.Versions[version]
	switch {
	case hadVersion && jsonEqual(old, record):
		// Keep the authored bytes; rewriting would only reformat.
	case hadVersion:
		warnings = append(warnings, fmt.Sprintf("%s: version %s changed in place; check the diff is not a consequential change that needs a new version", rec.Name, version))
		files = append(files, plannedFile{path: path.Join(rec.Name, versionsDir, version+".json"), data: record})
	default:
		files = append(files, plannedFile{path: path.Join(rec.Name, versionsDir, version+".json"), data: record})
	}

	for _, slot := range []struct {
		file     string
		existing []byte
		clear    bool
	}{
		{iconFileName, before.Icons.Light, before.ClearIcons.Light},
		{darkIconName, before.Icons.Dark, before.ClearIcons.Dark},
	} {
		file := slot.file
		icon := icons[file]
		if icon == nil {
			continue
		}
		if slot.clear {
			warnings = append(warnings, fmt.Sprintf("%s: %s: skipped stored icon because entry.json clears this slot", rec.Name, file))
			continue
		}
		if fetch == nil {
			missing = append(missing, fmt.Sprintf("%s: %s: icon reading is off", rec.Name, file))
			continue
		}
		data, err := fetch(ctx, *icon)
		if err != nil {
			missing = append(missing, fmt.Sprintf("%s: %s: %v", rec.Name, file, err))
			continue
		}
		if errs := checkIcon(file, data); len(errs) > 0 {
			missing = append(missing, fmt.Sprintf("%s: %s: %v", rec.Name, file, errors.Join(errs...)))
			continue
		}
		if !bytes.Equal(slot.existing, data) {
			files = append(files, plannedFile{path: path.Join(rec.Name, file), data: data})
		}
	}
	if serverIconData != nil && !bytes.Equal(before.ServerIcon, serverIconData) {
		files = append(files, plannedFile{path: path.Join(rec.Name, serverIconName), data: serverIconData})
	}

	if hasPrior && before.DefaultVersion != "" && before.DefaultVersion != version {
		warnings = append(warnings, fmt.Sprintf("%s: defaultVersion moves from %s to %s", rec.Name, before.DefaultVersion, version))
	}
	if !hasPrior || before.Published != rec.Published || before.DefaultVersion != version {
		entryJSON, err := marshalIndent(exportEntryFile{DefaultVersion: version, Published: rec.Published, Secrets: before.Secrets, ClearIcons: before.ClearIcons})
		if err != nil {
			return nil, nil, nil, nil, err.Error()
		}
		files = append(files, plannedFile{path: path.Join(rec.Name, entryFileName), data: entryJSON})
	}
	return files, missing, warnings, nil, ""
}

// isPlatformImage reports whether a server.icons item or record points at
// the platform's image endpoint. Those URLs carry one environment's asset
// IDs, so they are never exported. It shares referencesPlatformImage with
// catalogue validation, so preserved and hand-authored versions get the
// same check.
func isPlatformImage(item json.RawMessage) bool {
	return referencesPlatformImage(item)
}

// exportServerIcons removes platform-hosted icons from server.icons. When
// one is the version's only icon and a public PNG, its bytes are returned
// to be written as server-icon.png, which the seed publishes again in each
// environment. Other platform-hosted icons are reported as missing. changed
// reports whether server was modified; a failure means the icons could not
// be inspected, so nothing should be written.
func exportServerIcons(ctx context.Context, server map[string]json.RawMessage, fetch IconFetcher) (data []byte, changed bool, missing []string, failure string) {
	raw, ok := server["icons"]
	if !ok {
		return nil, false, nil, ""
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		if isPlatformImage(raw) {
			return nil, false, nil, "server.icons is not an array and references a platform-hosted image"
		}
		return nil, false, nil, ""
	}
	kept := make([]json.RawMessage, 0, len(items))
	var platform []int
	for i, item := range items {
		if isPlatformImage(item) {
			platform = append(platform, i)
			continue
		}
		kept = append(kept, item)
	}
	if len(platform) == 0 {
		return nil, false, nil, ""
	}
	if len(items) == 1 {
		var icon mcpregistry.CatalogIcon
		switch {
		case json.Unmarshal(items[0], &icon) != nil:
			missing = append(missing, serverIconName+": icon metadata is unreadable")
		case fetch == nil:
			missing = append(missing, serverIconName+": icon reading is off")
		default:
			fetched, err := fetch(ctx, icon)
			if err != nil {
				missing = append(missing, fmt.Sprintf("%s: %v", serverIconName, err))
			} else if err := checkServerIcon(fetched); err != nil {
				missing = append(missing, fmt.Sprintf("%s: %v", serverIconName, err))
			} else {
				data = fetched
			}
		}
	} else {
		for _, i := range platform {
			missing = append(missing, fmt.Sprintf("server.icons[%d]: a platform-hosted icon is only exported as %s when it is the version's only icon", i, serverIconName))
		}
	}
	if len(kept) == 0 {
		delete(server, "icons")
	} else {
		encoded, err := json.Marshal(kept)
		if err != nil {
			return nil, false, nil, fmt.Sprintf("encode server.icons: %v", err)
		}
		server["icons"] = encoded
	}
	return data, true, missing, ""
}

// sensitiveKeys are fields the privacy check reads, by lowercase spelling.
// A case variant of one could hide a value from the check while a
// case-insensitive reader still uses it, so variants are refused.
var sensitiveKeys = map[string]string{
	"issecret":             "isSecret",
	"value":                "value",
	"default":              "default",
	"choices":              "choices",
	"headers":              "headers",
	"variables":            "variables",
	"environmentvariables": "environmentVariables",
	"packagearguments":     "packageArguments",
	"runtimearguments":     "runtimeArguments",
	"remotes":              "remotes",
	"url":                  "url",
}

// arrayKeys must hold arrays wherever they appear.
var arrayKeys = []string{"headers", "environmentVariables", "packageArguments", "runtimeArguments", "remotes"}

// checkRecordPrivacy refuses records that could put private endpoints or
// credentials into the repository. It walks the whole record rather than
// known fields, so new or nested inputs are covered:
//
//   - any input marked isSecret that carries a value, default or choices;
//   - any header with a value or default, secret or not;
//   - any URL string with credentials, a credential-like or malformed query,
//     or a host that is not a public DNS name;
//   - remote URLs that are not https, or whose configured variable values
//     could change the host or make it private;
//   - package transport URLs whose configured argument or environment
//     values could do the same;
//   - connection fields it cannot inspect: wrong types, or keys that differ
//     only in case.
//
// Staff-curated entries should never trip it; when one does, a person
// decides what to do. Reasons name fields, never values.
func checkRecordPrivacy(raw json.RawMessage) []string {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return []string{"record is not valid JSON"}
	}
	rootObj, ok := v.(map[string]any)
	if !ok {
		return []string{"record is not a JSON object"}
	}
	if meta, ok := rootObj["_meta"].(map[string]any); ok {
		// Removed before writing; icon sources are checked when downloaded.
		trimmed := make(map[string]any, len(meta))
		maps.Copy(trimmed, meta)
		for _, ns := range backendOwnedNamespaces {
			delete(trimmed, ns)
		}
		rootObj["_meta"] = trimmed
	}
	var problems []string
	walkPrivacy("", rootObj, false, &problems)
	if server, ok := rootObj["server"].(map[string]any); ok {
		remotes, _ := server["remotes"].([]any)
		for i, r := range remotes {
			if remote, ok := r.(map[string]any); ok {
				problems = append(problems, checkRemoteURL(fmt.Sprintf("server.remotes[%d]", i), remote)...)
			}
		}
		packages, _ := server["packages"].([]any)
		for i, p := range packages {
			if pkg, ok := p.(map[string]any); ok {
				problems = append(problems, checkPackageTransport(fmt.Sprintf("server.packages[%d]", i), pkg)...)
			}
		}
	}
	return problems
}

// checkPackageTransport checks a package's transport URL with every
// configured value of the package's named arguments and environment
// variables substituted, since the schema lets transport URL templates
// reference them.
func checkPackageTransport(at string, pkg map[string]any) []string {
	transport, _ := pkg["transport"].(map[string]any)
	raw, _ := transport["url"].(string)
	if raw == "" {
		return nil
	}
	bindings := map[string]map[string]any{}
	for _, key := range []string{"packageArguments", "runtimeArguments", "environmentVariables"} {
		inputs, _ := pkg[key].([]any)
		for _, in := range inputs {
			input, _ := in.(map[string]any)
			if name, ok := input["name"].(string); ok && name != "" {
				if _, dup := bindings[name]; dup {
					return []string{fmt.Sprintf("%s has more than one input bound to a transport URL variable", at)}
				}
				bindings[name] = input
			}
		}
	}
	return checkTemplateURL(at+".transport", raw, bindings)
}

func walkPrivacy(at string, v any, inHeaders bool, problems *[]string) {
	join := func(key string) string {
		if at == "" {
			return key
		}
		return at + "." + key
	}
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		folded := map[string]string{}
		for _, k := range keys {
			lower := strings.ToLower(k)
			if other, ok := folded[lower]; ok {
				*problems = append(*problems, fmt.Sprintf("%s has keys %q and %q that differ only in case", nonEmpty(at), other, k))
			}
			folded[lower] = k
			if exact, ok := sensitiveKeys[lower]; ok && k != exact {
				*problems = append(*problems, fmt.Sprintf("%s is a case variant of %s", join(k), exact))
			}
		}
		if secret, ok := t["isSecret"]; ok {
			isSecret, isBool := secret.(bool)
			if !isBool {
				*problems = append(*problems, fmt.Sprintf("%s is not a boolean", join("isSecret")))
			} else if isSecret && hasValue(t) {
				*problems = append(*problems, fmt.Sprintf("%s is secret and has a value, default or choices", nonEmpty(at)))
			}
		}
		if inHeaders && hasKeyValue(t, "value", "default") {
			*problems = append(*problems, fmt.Sprintf("%s sets a connection header value; header values are never exported", nonEmpty(at)))
		}
		for _, k := range arrayKeys {
			if val, ok := t[k]; ok {
				if _, isArray := val.([]any); !isArray {
					*problems = append(*problems, fmt.Sprintf("%s is not an array", join(k)))
				}
			}
		}
		if val, ok := t["variables"]; ok {
			if _, isObject := val.(map[string]any); !isObject {
				*problems = append(*problems, fmt.Sprintf("%s is not an object", join("variables")))
			}
		}
		for _, k := range keys {
			walkPrivacy(join(k), t[k], k == "headers", problems)
		}
	case []any:
		for i, e := range t {
			walkPrivacy(fmt.Sprintf("%s[%d]", at, i), e, inHeaders, problems)
		}
	case string:
		lower := strings.ToLower(t)
		if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") {
			if reason := urlProblem(t); reason != "" {
				*problems = append(*problems, fmt.Sprintf("%s %s", nonEmpty(at), reason))
			}
		}
	}
}

func nonEmpty(at string) string {
	if at == "" {
		return "record"
	}
	return at
}

// hasValue reports whether an input supplies a value, default or choices.
func hasValue(obj map[string]any) bool {
	if hasKeyValue(obj, "value", "default") {
		return true
	}
	choices, ok := obj["choices"]
	if !ok {
		return false
	}
	list, isList := choices.([]any)
	return !isList || len(list) > 0
}

// hasKeyValue reports whether any key is present with something other than
// null or an empty string.
func hasKeyValue(obj map[string]any, keys ...string) bool {
	for _, k := range keys {
		val, ok := obj[k]
		if !ok || val == nil {
			continue
		}
		if s, isString := val.(string); isString && s == "" {
			continue
		}
		return true
	}
	return false
}

// urlVariable matches a remote URL template variable such as {tenant}.
var urlVariable = regexp.MustCompile(`\{[^{}]*\}`)

// unsafeVariableChars could change a URL's host, port, path or query when
// substituted into a template.
const unsafeVariableChars = "/@:?#\\ \t\r\n%"

// checkRemoteURL requires https and checks the URL with every configured
// variable value substituted, since a value can supply a private host.
func checkRemoteURL(at string, remote map[string]any) []string {
	raw, _ := remote["url"].(string)
	if !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return []string{fmt.Sprintf("%s.url is not https", at)}
	}
	variables, _ := remote["variables"].(map[string]any)
	bindings := make(map[string]map[string]any, len(variables))
	for name, v := range variables {
		variable, _ := v.(map[string]any)
		bindings[name] = variable
	}
	return checkTemplateURL(at, raw, bindings)
}

// checkTemplateURL checks raw with each configured value of each bound
// variable substituted. Reasons name the field, never the variable or value.
func checkTemplateURL(at, raw string, bindings map[string]map[string]any) []string {
	names := make([]string, 0, len(bindings))
	for name := range bindings {
		names = append(names, name)
	}
	sort.Strings(names)
	var problems []string
	for _, name := range names {
		if !strings.Contains(raw, "{"+name+"}") {
			continue
		}
		for _, value := range configuredValues(bindings[name]) {
			if strings.ContainsAny(value, unsafeVariableChars) {
				problems = append(problems, fmt.Sprintf("%s.url has a variable with a configured value that can change the URL's host or path", at))
				break
			}
			substituted := strings.ReplaceAll(raw, "{"+name+"}", value)
			if reason := urlProblem(substituted); reason != "" {
				problems = append(problems, fmt.Sprintf("%s.url with a configured variable value %s", at, reason))
				break
			}
		}
	}
	return problems
}

// configuredValues returns the string values an input supplies.
func configuredValues(input map[string]any) []string {
	var values []string
	for _, k := range []string{"value", "default"} {
		if s, ok := input[k].(string); ok && s != "" {
			values = append(values, s)
		}
	}
	choices, _ := input["choices"].([]any)
	for _, c := range choices {
		if s, ok := c.(string); ok && s != "" {
			values = append(values, s)
		}
	}
	return values
}

// privateHostSuffixes are DNS suffixes that only resolve inside a network.
var privateHostSuffixes = []string{".local", ".localhost", ".internal", ".lan", ".corp", ".home.arpa", ".intranet"}

// credentialQueryKey matches URL query parameters that commonly carry
// credentials.
var credentialQueryKey = regexp.MustCompile(`(?i)(key|token|secret|auth|sig|password|session|credential)`)

// urlProblem explains why a URL must not be exported, or returns "".
// Unfilled template variables are replaced with a placeholder label.
func urlProblem(raw string) string {
	u, err := url.Parse(urlVariable.ReplaceAllString(raw, "x"))
	if err != nil || u.Host == "" {
		return "is not an absolute URL"
	}
	if u.User != nil {
		return "contains credentials"
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "has a malformed query"
	}
	for key := range query {
		if credentialQueryKey.MatchString(key) {
			return fmt.Sprintf("has a %q query parameter that may carry a credential", key)
		}
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if net.ParseIP(host) != nil {
		return "uses an IP address instead of a public host name"
	}
	if !strings.Contains(host, ".") || host == "localhost" {
		return "is not a public host name"
	}
	for _, suffix := range privateHostSuffixes {
		if strings.HasSuffix(host, suffix) {
			return fmt.Sprintf("uses a private %s host", suffix)
		}
	}
	return ""
}

// exportEntryFile is entry.json in the key order authored files use.
type exportEntryFile struct {
	DefaultVersion string                        `json:"defaultVersion"`
	Published      bool                          `json:"published"`
	Secrets        []SecretSlot                  `json:"secrets,omitempty"`
	ClearIcons     mcpregistry.CatalogIconClears `json:"clearIcons,omitzero"`
}

// encodeObject encodes obj with the first keys in order, then the rest
// sorted, indented the way authored files are. Values are kept as stored.
func encodeObject(obj map[string]json.RawMessage, first ...string) (json.RawMessage, error) {
	keys := make([]string, 0, len(obj))
	seen := map[string]bool{}
	for _, k := range first {
		if _, ok := obj[k]; ok {
			keys = append(keys, k)
			seen[k] = true
		}
	}
	rest := make([]string, 0, len(obj))
	for k := range obj {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	keys = append(keys, rest...)

	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := marshalCompact(k)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		buf.Write(obj[k])
	}
	buf.WriteByte('}')
	var out bytes.Buffer
	if err := json.Indent(&out, buf.Bytes(), "", "  "); err != nil {
		return nil, fmt.Errorf("encode record: %w", err)
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func marshalCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func marshalIndent(v any) ([]byte, error) {
	compact, err := marshalCompact(v)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if err := json.Indent(&out, compact, "", "  "); err != nil {
		return nil, fmt.Errorf("encode: %w", err)
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

// jsonEqual compares JSON documents ignoring formatting and key order.
// Numbers are compared as written, so precision is never lost.
func jsonEqual(a, b []byte) bool {
	decode := func(data []byte) (any, bool) {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var v any
		return v, dec.Decode(&v) == nil
	}
	va, okA := decode(a)
	vb, okB := decode(b)
	return okA && okB && reflect.DeepEqual(va, vb)
}

func listFiles(fsys fs.FS) ([]string, error) {
	var files []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list entries directory: %w", err)
	}
	return files, nil
}

// writeEntry writes one entry's files in order through root, which refuses
// paths that would leave the entries directory, including through
// symlinks. Each file is replaced atomically. If writing a new entry
// fails, its directory is removed so the catalogue stays loadable.
func writeEntry(root *os.Root, name string, isNew bool, files []plannedFile) error {
	for _, f := range files {
		if err := replaceFile(root, f.path, f.data); err != nil {
			if isNew {
				_ = root.RemoveAll(name)
			}
			return err
		}
	}
	return nil
}

func replaceFile(root *os.Root, p string, data []byte) error {
	if !fs.ValidPath(p) {
		return fmt.Errorf("invalid path %q", p)
	}
	dir := path.Dir(p)
	if err := root.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	tmp := path.Join(dir, "."+path.Base(p)+".export-tmp")
	if err := root.WriteFile(tmp, data, 0o644); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("write %s: %w", p, err)
	}
	if err := root.Rename(tmp, p); err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("replace %s: %w", p, err)
	}
	return nil
}
