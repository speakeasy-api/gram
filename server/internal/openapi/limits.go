package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/speakeasy-api/openapi/jsonschema/oas3"
	"github.com/speakeasy-api/openapi/openapi"
	"github.com/speakeasy-api/openapi/references"
)

const (
	// MaxDocumentsPerDeployment caps how many OpenAPI documents a single
	// deployment may include. Typical projects attach 1 to 10 sources; 50
	// leaves generous headroom while bounding total extraction work.
	MaxDocumentsPerDeployment = 50

	// MaxPathsPerDocument caps how many path items one OpenAPI document may
	// declare so specs with large numbers of empty paths terminate early.
	MaxPathsPerDocument = 5_000

	// MaxOperationsPerDocument caps how many HTTP operations one OpenAPI
	// document may declare across all paths and methods. Large real-world
	// specifications (thousands of operations, including this repository's
	// 1,042-operation API spec) pass comfortably below 5,000.
	MaxOperationsPerDocument = 5_000

	// MaxInlineCycles caps recursive calls inside oas3.Inline. Real-world
	// schemas resolve well under a few thousand steps; 50,000 leaves headroom
	// for complex graphs while stopping fan-out DAGs promptly.
	MaxInlineCycles int64 = 50_000

	// MaxSchemaDepth caps nesting depth across inline sub-schemas and $ref
	// chains (excluding valid circular back-edges). Real API schemas stay well
	// below 20 levels; 64 stops deeply nested inputs before recursive inlining
	// or marshaling grows the stack.
	MaxSchemaDepth = 64

	// maxSchemaDepthCheckVisits bounds total schema node visits during the
	// pre-inlining depth walk so exponential reference fan-out stops before
	// inlining allocates.
	maxSchemaDepthCheckVisits = 50_000

	// MaxOperationSchemaBytes caps the serialized JSON schema size of a single
	// operation or cached inlined schema. In large real-world specs individual
	// operation schemas stay well under 64 KiB; 4 MiB leaves wide headroom.
	MaxOperationSchemaBytes = 4 << 20 // 4 MiB

	// MaxTotalInlinedSchemaBytes caps the aggregate serialized schema bytes
	// produced across all operations (or held in the inlined schema cache) for
	// one OpenAPI document. A 1,042-operation API spec produces under 1 MiB;
	// 64 MiB leaves wide headroom while capping per-document memory.
	MaxTotalInlinedSchemaBytes = 64 << 20 // 64 MiB

	// DefaultEvaluationTimeout bounds synchronous OpenAPI evaluation in the
	// API server. Large multi-megabyte specifications extract in a few seconds;
	// 30 seconds leaves headroom while keeping request handlers bounded.
	DefaultEvaluationTimeout = 30 * time.Second
)

// ErrDocumentLimitExceeded reports that an OpenAPI document or deployment
// crossed a configured size, count, depth, or expansion limit.
var ErrDocumentLimitExceeded = errors.New("openapi document limit exceeded")

// errSchemaBufferLimitExceeded signals that a bounded marshal buffer crossed
// its byte limit.
var errSchemaBufferLimitExceeded = errors.New("schema marshal buffer exceeded limit")

// errOpSchemaLimitExceeded and errDocSchemaLimitExceeded distinguish per-operation
// from per-document byte budget exhaustion inside bounded schema helpers.
var (
	errOpSchemaLimitExceeded  = errors.New("operation schema byte budget exceeded")
	errDocSchemaLimitExceeded = errors.New("document schema byte budget exceeded")
)

// schemaBudget tracks remaining serialized schema bytes across concurrent
// extraction workers for one OpenAPI document.
type schemaBudget struct {
	// remaining is the byte allowance left before MaxTotalInlinedSchemaBytes
	// is reached.
	remaining atomic.Int64
}

func newSchemaBudget(limit int64) *schemaBudget {
	b := &schemaBudget{} //nolint:exhaustruct_v5 // atomic.Int64 must start from its zero value before Store.
	b.remaining.Store(limit)
	return b
}

// currentRemaining returns the non-negative bytes left in the budget.
func (b *schemaBudget) currentRemaining() int64 {
	return max(0, b.remaining.Load())
}

// charge atomically deducts n bytes from the budget when sufficient allowance
// is available, and leaves the counter untouched when returning false.
func (b *schemaBudget) charge(n int64) bool {
	if n <= 0 {
		return true
	}
	for {
		rem := b.remaining.Load()
		if rem < n {
			return false
		}
		if b.remaining.CompareAndSwap(rem, rem-n) {
			return true
		}
	}
}

// release returns unused reserved bytes back to the budget.
func (b *schemaBudget) release(n int64) {
	if n <= 0 {
		return
	}
	b.remaining.Add(n)
}

type paramSettingsEntry struct {
	name  string
	proxy *OpenapiV3ParameterProxy
}

// encodeParameterSettingsBounded encodes a map of parameter settings
// incrementally in sorted key order, reserving each entry's encoded byte length
// against opBudget and outputBudget before marshaling that entry.
func encodeParameterSettingsBounded(
	entries []paramSettingsEntry,
	opBudget *schemaBudget,
	outputBudget *schemaBudget,
) (_ []byte, retErr error) {
	sorted := slices.Clone(entries)
	slices.SortFunc(sorted, func(a, b paramSettingsEntry) int {
		return strings.Compare(a.name, b.name)
	})

	var opCharged, docCharged int64
	defer func() {
		if retErr != nil {
			if opBudget != nil && opCharged > 0 {
				opBudget.release(opCharged)
			}
			if outputBudget != nil && docCharged > 0 {
				outputBudget.release(docCharged)
			}
		}
	}()

	chargeBoth := func(n int64) error {
		if n <= 0 {
			return nil
		}
		if opBudget != nil && !opBudget.charge(n) {
			return fmt.Errorf("%w: operation parameter settings exceeded the %d MiB per-operation limit", ErrDocumentLimitExceeded, MaxOperationSchemaBytes>>20)
		}
		opCharged += n
		if outputBudget != nil && !outputBudget.charge(n) {
			return fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
		}
		docCharged += n
		return nil
	}

	releaseBoth := func(n int64) {
		if n <= 0 {
			return
		}
		if opBudget != nil {
			opBudget.release(n)
			opCharged -= n
		}
		if outputBudget != nil {
			outputBudget.release(n)
			docCharged -= n
		}
	}

	if err := chargeBoth(2); err != nil { // "{}"
		return nil, err
	}

	var out bytes.Buffer
	out.WriteByte('{')

	for i, entry := range sorted {
		needComma := i > 0
		estBytes := encodedParameterSettingsEntryBytes(entry.name, entry.proxy, needComma)
		if err := chargeBoth(estBytes); err != nil {
			return nil, err
		}

		keyJSON, err := json.Marshal(entry.name)
		if err != nil {
			return nil, fmt.Errorf("error marshalling parameter key: %w", err)
		}
		valJSON, err := json.Marshal(entry.proxy)
		if err != nil {
			return nil, fmt.Errorf("error marshalling parameter specifications: %w", err)
		}

		actualBytes := int64(len(keyJSON)) + 1 + int64(len(valJSON))
		if needComma {
			actualBytes++
		}
		if actualBytes > estBytes {
			if err := chargeBoth(actualBytes - estBytes); err != nil {
				return nil, err
			}
		} else if actualBytes < estBytes {
			releaseBoth(estBytes - actualBytes)
		}

		if needComma {
			out.WriteByte(',')
		}
		out.Write(keyJSON)
		out.WriteByte(':')
		out.Write(valJSON)
	}

	out.WriteByte('}')
	return out.Bytes(), nil
}

// encodedParameterSettingsEntryBytes computes the exact JSON byte length of one
// `"key":<proxy>` object entry (plus optional leading comma) produced by
// encoding/json without allocating.
func encodedParameterSettingsEntryBytes(key string, p *OpenapiV3ParameterProxy, needComma bool) int64 {
	n := encodedJSONStringLen(key) + 1 + 2 // key + ':' + "{}"
	if needComma {
		n++
	}
	if p == nil {
		return n + 2 // "null" vs "{}" (+2)
	}

	fields := 0
	addField := func(nameLen, valLen int64) {
		if fields > 0 {
			n++ // ','
		}
		n += nameLen + 3 + valLen // `"name":` + value
		fields++
	}
	boolLen := func(v bool) int64 {
		if v {
			return 4
		}
		return 5
	}

	if len(p.Schema) > 0 {
		addField(int64(len("schema")), int64(len(p.Schema)))
	}
	if p.In != "" {
		addField(int64(len("in")), encodedJSONStringLen(p.In))
	}
	if p.Name != "" {
		addField(int64(len("name")), encodedJSONStringLen(p.Name))
	}
	if p.Description != "" {
		addField(int64(len("description")), encodedJSONStringLen(p.Description))
	}
	if p.Required != nil {
		addField(int64(len("required")), boolLen(*p.Required))
	}
	if p.Deprecated {
		addField(int64(len("deprecated")), 4)
	}
	if p.AllowEmptyValue {
		addField(int64(len("allowEmptyValue")), 4)
	}
	if p.Style != "" {
		addField(int64(len("style")), encodedJSONStringLen(p.Style))
	}
	if p.Explode != nil {
		addField(int64(len("explode")), boolLen(*p.Explode))
	}
	return n
}

// encodedJSONStringLen returns the exact byte length encoding/json produces for
// s with default HTML escaping enabled.
func encodedJSONStringLen(s string) int64 {
	n := int64(2) // opening and closing quotes
	for i := 0; i < len(s); {
		if b := s[i]; b < utf8.RuneSelf {
			switch b {
			case '\\', '"', '\b', '\f', '\n', '\r', '\t':
				n += 2
			case '<', '>', '&':
				n += 6
			default:
				if b < 0x20 {
					n += 6
				} else {
					n++
				}
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			n += 3 // U+FFFD replacement bytes
		case r == '\u2028' || r == '\u2029':
			n += 6
		default:
			n += int64(size)
		}
		i += size
	}
	return n
}

// limitedBytesBuffer accumulates bytes up to limit without allocating past it.
type limitedBytesBuffer struct {
	buf   bytes.Buffer
	limit int64
}

func newLimitedBytesBuffer(limit int64) *limitedBytesBuffer {
	return &limitedBytesBuffer{
		buf:   bytes.Buffer{},
		limit: limit,
	}
}

func (w *limitedBytesBuffer) Write(p []byte) (int, error) {
	if int64(w.buf.Len())+int64(len(p)) > w.limit {
		return 0, errSchemaBufferLimitExceeded
	}
	return w.buf.Write(p) //nolint:wrapcheck // bytes.Buffer.Write never returns an error
}

func (w *limitedBytesBuffer) Bytes() []byte {
	return w.buf.Bytes()
}

func (w *limitedBytesBuffer) String() string {
	return w.buf.String()
}

// marshalLimitForBudget returns the byte cap for a single schema marshal given
// the per-operation cap and the remaining document budget.
func marshalLimitForBudget(perOpCap int64, budget *schemaBudget) (int64, bool) {
	if budget == nil {
		return perOpCap, true
	}
	rem := budget.currentRemaining()
	if rem <= 0 {
		return 0, false
	}
	return min(perOpCap, rem), true
}

// checkSchemaDepth walks a schema tree before inlining, following internal
// references with active-path cycle detection, and fails if nesting depth
// exceeds maxDepth or node visits exceed maxVisits.
func checkSchemaDepth(
	ctx context.Context,
	doc *openapi.OpenAPI,
	schema *oas3.JSONSchema[oas3.Referenceable],
	maxDepth int,
	maxVisits int,
) error {
	visits := 0
	activeRefs := make(map[string]struct{})
	return walkSchemaDepth(ctx, doc, schema, 0, maxDepth, &visits, maxVisits, activeRefs)
}

func walkSchemaDepth(
	ctx context.Context,
	doc *openapi.OpenAPI,
	schema *oas3.JSONSchema[oas3.Referenceable],
	depth int,
	maxDepth int,
	visits *int,
	maxVisits int,
	activeRefs map[string]struct{},
) error {
	if schema == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err //nolint:wrapcheck // preserve context cancellation/deadline sentinel
	}
	if depth > maxDepth {
		return fmt.Errorf("%w: schema nesting depth exceeded the limit of %d levels", ErrDocumentLimitExceeded, maxDepth)
	}
	*visits++
	if *visits > maxVisits {
		return fmt.Errorf("%w: schema reference expansion exceeded the limit of %d steps", ErrDocumentLimitExceeded, maxVisits)
	}

	if _, err := schema.Resolve(ctx, oas3.ResolveOptions{
		TargetLocation:      "/",
		RootDocument:        doc,
		DisableExternalRefs: true,
		SkipValidation:      true,
	}); err != nil {
		// Leave invalid or unresolvable references to oas3.Inline so ordinary
		// per-operation errors remain per-operation skips rather than aborting
		// the whole document.
		return nil
	}

	resolved := schema.GetResolvedSchema()
	if resolved == nil || resolved.IsBool() {
		return nil
	}

	if schema.IsReference() {
		absRef := schema.GetAbsRef()
		if absRef.GetURI() == "" {
			absRef = references.Reference("/" + absRef.String())
		}
		refKey := absRef.String()
		if _, seen := activeRefs[refKey]; seen {
			return nil
		}
		activeRefs[refKey] = struct{}{}
		defer delete(activeRefs, refKey)
	}

	js := resolved.GetSchema()
	if js == nil {
		return nil
	}

	nextDepth := depth + 1

	for _, s := range js.AllOf {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}
	for _, s := range js.OneOf {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}
	for _, s := range js.AnyOf {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}
	for _, s := range js.PrefixItems {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}

	singleChildren := []*oas3.JSONSchema[oas3.Referenceable]{
		js.Contains,
		js.If,
		js.Then,
		js.Else,
		js.PropertyNames,
		js.UnevaluatedItems,
		js.UnevaluatedProperties,
		js.Items,
		js.ContentSchema,
		js.Not,
		js.AdditionalProperties,
	}
	for _, s := range singleChildren {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}

	for _, s := range js.DependentSchemas.All() {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}
	for _, s := range js.PatternProperties.All() {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}
	for _, s := range js.Properties.All() {
		if err := walkSchemaDepth(ctx, doc, s, nextDepth, maxDepth, visits, maxVisits, activeRefs); err != nil {
			return err
		}
	}

	return nil
}
