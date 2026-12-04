package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func newBoundsExtractorTask(name, slug string) ToolExtractorTask {
	return ToolExtractorTask{
		Parser:       "speakeasy",
		ProjectID:    uuid.MustParse("12345678-1234-1234-1234-123456789012"),
		DeploymentID: uuid.MustParse("87654321-4321-4321-4321-210987654321"),
		DocumentID:   uuid.MustParse("11111111-2222-3333-4444-555555555555"),
		DocInfo: &types.OpenAPIv3DeploymentAsset{
			ID:      "11111111-2222-3333-4444-555555555555",
			AssetID: "22222222-2222-3333-4444-555555555555",
			Name:    name,
			Slug:    types.Slug(slug),
		},
		DocURL:             nil,
		ProjectSlug:        "test-project",
		OrgSlug:            "test-org",
		OnOperationSkipped: nil,
	}
}

// buildFanOutOpenAPIDoc produces a small OpenAPI 3.1 JSON document where each
// component schema references the next level twice, creating 2^levels expanded
// nodes on naive inlining.
func buildFanOutOpenAPIDoc(levels int) []byte {
	var b strings.Builder
	b.WriteString(`{"openapi":"3.1.0","info":{"title":"FanOut","version":"1.0.0"},`)
	b.WriteString(`"paths":{"/bomb":{"post":{"operationId":"bomb","requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/L0"}}}},"responses":{"200":{"description":"ok"}}}}},`)
	b.WriteString(`"components":{"schemas":{`)
	for i := range levels {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"L%d":{"type":"object","properties":{"a":{"$ref":"#/components/schemas/L%d"},"b":{"$ref":"#/components/schemas/L%d"}}}`, i, i+1, i+1)
	}
	fmt.Fprintf(&b, `,"L%d":{"type":"string"}}}}`, levels)
	return []byte(b.String())
}

// buildDeepOpenAPIDoc produces a small OpenAPI 3.1 JSON document with a linear
// $ref chain of depth levels.
func buildDeepOpenAPIDoc(levels int) []byte {
	var b strings.Builder
	b.WriteString(`{"openapi":"3.1.0","info":{"title":"Deep","version":"1.0.0"},`)
	b.WriteString(`"paths":{"/deep":{"post":{"operationId":"deep","requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/D0"}}}},"responses":{"200":{"description":"ok"}}}}},`)
	b.WriteString(`"components":{"schemas":{`)
	for i := range levels {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"D%d":{"type":"object","properties":{"next":{"$ref":"#/components/schemas/D%d"}}}`, i, i+1)
	}
	fmt.Fprintf(&b, `,"D%d":{"type":"string"}}}}`, levels)
	return []byte(b.String())
}

// buildManyOperationsOpenAPIDoc builds a valid OpenAPI 3.1 JSON document with
// count minimal GET operations.
func buildManyOperationsOpenAPIDoc(count int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"openapi":"3.1.0","info":{"title":"ManyOps","version":"1.0.0"},"paths":{`)
	for i := range count {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"/op/%d":{"get":{"operationId":"op_%d","responses":{"200":{"description":"ok"}}}}`, i, i)
	}
	b.WriteString(`}}`)
	return b.Bytes()
}

// buildSharedLargeSchemaDoc builds a small document with opCount operations
// that each reference a shared component schema of approximately payloadBytes.
func buildSharedLargeSchemaDoc(opCount int, payloadBytes int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"openapi":"3.1.0","info":{"title":"LargeShared","version":"1.0.0"},"paths":{`)
	for i := range opCount {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"/op/%d":{"post":{"operationId":"op_%d","requestBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Shared"}}}},"responses":{"200":{"description":"ok"}}}}`, i, i)
	}
	b.WriteString(`},"components":{"schemas":{"Shared":{"type":"object","description":"`)
	b.Write(bytes.Repeat([]byte("s"), payloadBytes))
	b.WriteString(`","properties":{"id":{"type":"string"}}}}}}`)
	return b.Bytes()
}

func TestExtractDocumentSpeakeasy_FanOutReferencesFailWithinBudget(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	doc := buildFanOutOpenAPIDoc(22)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	start := time.Now()
	_, err := extractDocumentSpeakeasy(ctx, logger, tracer, doc, newBoundsExtractorTask("fanout", "fanout"))
	elapsed := time.Since(start)

	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.NoError(t, ctx.Err(), "extraction must fail under its cycle/size budget before the test timeout")
	require.Less(t, elapsed, 4*time.Second)
}

func TestExtractDocumentSpeakeasy_DeepSchemaFailsDepthLimit(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	doc := buildDeepOpenAPIDoc(MaxSchemaDepth + 10)

	_, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, newBoundsExtractorTask("deep", "deep"))
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), fmt.Sprintf("%d levels", MaxSchemaDepth))
}

func TestExtractDocumentSpeakeasy_CircularSchemaWithinDepthSucceeds(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	doc := []byte(`{
		"openapi": "3.1.0",
		"info": {"title": "Circular", "version": "1.0.0"},
		"paths": {
			"/nodes": {
				"post": {
					"operationId": "createNode",
					"requestBody": {
						"required": true,
						"content": {
							"application/json": {
								"schema": {"$ref": "#/components/schemas/Node"}
							}
						}
					},
					"responses": {"200": {"description": "ok"}}
				}
			}
		},
		"components": {
			"schemas": {
				"Node": {
					"type": "object",
					"required": ["name"],
					"properties": {
						"name": {"type": "string"},
						"parent": {"$ref": "#/components/schemas/Node"}
					}
				}
			}
		}
	}`)

	extracted, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, newBoundsExtractorTask("circular", "circular"))
	require.NoError(t, err)
	require.Len(t, extracted.operations, 1)
	require.NotNil(t, extracted.operations[0].def)
}

func TestExtractDocumentSpeakeasy_OperationLimitExceeded(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	doc := buildManyOperationsOpenAPIDoc(MaxOperationsPerDocument + 1)

	_, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, newBoundsExtractorTask("many-ops", "many-ops"))
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), fmt.Sprintf("%d", MaxOperationsPerDocument))
}

func TestExtractDocumentSpeakeasy_CountsOptionsAndTraceTowardOperationLimit(t *testing.T) {
	t.Parallel()

	// Build 2,501 paths each declaring OPTIONS and TRACE (5,002 operations > 5,000).
	var b bytes.Buffer
	b.WriteString(`{"openapi":"3.1.0","info":{"title":"OptionsTrace","version":"1.0.0"},"paths":{`)
	for i := range (MaxOperationsPerDocument / 2) + 1 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `"/p/%d":{"options":{"responses":{"200":{"description":"ok"}}},"trace":{"responses":{"200":{"description":"ok"}}}}`, i)
	}
	b.WriteString(`}}`)

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")

	_, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, b.Bytes(), newBoundsExtractorTask("options-trace", "options-trace"))
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), fmt.Sprintf("%d", MaxOperationsPerDocument))
}

func TestExtractDocumentSpeakeasy_ParameterSettingsChargedToBudget(t *testing.T) {
	t.Parallel()

	// Each parameter has a 512 KiB description on the parameter itself while its
	// schema already has its own short description, so the 512 KiB description
	// is serialized only into querySettings (10 params = ~5 MiB > 4 MiB op cap).
	longDesc := strings.Repeat("d", 512<<10)
	var b bytes.Buffer
	b.WriteString(`{"openapi":"3.1.0","info":{"title":"ParamSettings","version":"1.0.0"},"paths":{"/q":{"get":{"operationId":"q","parameters":[`)
	for i := range 10 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"p%d","in":"query","description":"%s","schema":{"type":"string","description":"short"}}`, i, longDesc)
	}
	b.WriteString(`],"responses":{"200":{"description":"ok"}}}}}}`)

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")

	_, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, b.Bytes(), newBoundsExtractorTask("param-settings", "param-settings"))
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), fmt.Sprintf("%d MiB", MaxOperationSchemaBytes>>20))
}

func TestExtractDocumentSpeakeasy_TotalInlinedSchemaSizeLimitExceeded(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	// 140 operations each referencing a 512 KiB shared schema expand to ~70 MiB
	// of serialized tool schemas, crossing the 64 MiB aggregate budget.
	doc := buildSharedLargeSchemaDoc(140, 512<<10)

	_, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, newBoundsExtractorTask("large-total", "large-total"))
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), fmt.Sprintf("%d MiB", MaxTotalInlinedSchemaBytes>>20))
}

func TestExtractDocumentSpeakeasy_WorkerPanicBecomesError(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	// Use an unsupported request body content type so the extractor goroutine
	// invokes task.OnOperationSkipped, where we inject a panic.
	doc := []byte(`{
		"openapi": "3.1.0",
		"info": {"title": "Panic", "version": "1.0.0"},
		"paths": {
			"/panic": {
				"post": {
					"operationId": "panicOp",
					"requestBody": {
						"content": {
							"application/octet-stream": {
								"schema": {"type": "string"}
							}
						}
					},
					"responses": {"200": {"description": "ok"}}
				}
			}
		}
	}`)

	task := newBoundsExtractorTask("panic-doc", "panic-doc")
	task.OnOperationSkipped = func(error) {
		panic("simulated worker panic")
	}

	extracted, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, doc, task)
	require.Nil(t, extracted)
	require.Error(t, err)
	require.Contains(t, err.Error(), "simulated worker panic")
	require.Contains(t, err.Error(), "panicOp")
}

func TestDoSpeakeasy_LimitExceededReturnsPermanentUserFacingError(t *testing.T) {
	t.Parallel()

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	extractor := &ToolExtractor{
		logger:       logger,
		tracer:       tracer,
		db:           nil,
		feature:      nil,
		assetStorage: nil,
	}
	tx := repo.New(&MockedDBTX{recordedQueryRows: [][]any{}, recordedExec: [][]any{}})

	_, err := extractor.doSpeakeasy(t.Context(), logger, tracer, tx, buildFanOutOpenAPIDoc(22), newBoundsExtractorTask("fanout-api", "fanout-api"))
	require.Error(t, err)
	require.ErrorIs(t, err, oops.ErrPermanent)
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), "fanout-api")
}

func TestEvaluateDocumentChange_RespectsExpiredContext(t *testing.T) {
	t.Parallel()

	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")
	docInfo := newBoundsExtractorTask("eval", "eval").DocInfo

	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := EvaluateDocumentChange(ctx, tracer, docInfo, nil, buildManyOperationsOpenAPIDoc(100))
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestCompareToolInputs_RespectsExpiredContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()

	before := []byte(`{"type":"object","properties":{"body":{"type":"object","properties":{"a":{"type":"string"}}}}}`)
	after := []byte(`{"type":"object","properties":{"body":{"type":"object","properties":{"b":{"type":"string"}}}}}`)

	_, _, err := compareToolInputs(ctx, before, after)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestConcurrentSchemaCache_WithDocLockUnlocksOnPanic(t *testing.T) {
	t.Parallel()

	cache := newConcurrentSchemaCache(newSchemaBudget(MaxTotalInlinedSchemaBytes))

	func() {
		defer func() {
			r := recover()
			require.Equal(t, "simulated lock panic", r)
		}()
		cache.withDocLock(func() {
			panic("simulated lock panic")
		})
	}()

	acquired := make(chan struct{})
	go func() {
		cache.withDocLock(func() {
			close(acquired)
		})
	}()

	select {
	case <-acquired:
	case <-time.After(2 * time.Second):
		t.Fatal("docMu remained locked after panic inside withDocLock")
	}
}

func TestExtractDocumentSpeakeasy_RepeatedCachedParamsRespectOperationBudget(t *testing.T) {
	t.Parallel()

	// Build a single operation with 12 query parameters that each reference the
	// same 512 KiB schema (~6 MiB total > 4 MiB MaxOperationSchemaBytes).
	var b bytes.Buffer
	b.WriteString(`{"openapi":"3.1.0","info":{"title":"RepeatedParams","version":"1.0.0"},"paths":{"/search":{"get":{"operationId":"search","parameters":[`)
	for i := range 12 {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"name":"p%d","in":"query","schema":{"$ref":"#/components/schemas/BigParam"}}`, i)
	}
	b.WriteString(`],"responses":{"200":{"description":"ok"}}}}},"components":{"schemas":{"BigParam":{"type":"string","description":"`)
	b.Write(bytes.Repeat([]byte("p"), 512<<10))
	b.WriteString(`"}}}}`)

	logger := testenv.NewLogger(t)
	tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")

	_, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, b.Bytes(), newBoundsExtractorTask("repeated-params", "repeated-params"))
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), fmt.Sprintf("%d MiB", MaxOperationSchemaBytes>>20))
}

type oversizedBlobStore struct {
	assets.BlobStore
	size int64
}

func (s oversizedBlobStore) Read(context.Context, *url.URL) (io.ReadCloser, error) {
	return io.NopCloser(io.LimitReader(infiniteZeroReader{}, s.size)), nil
}

type infiniteZeroReader struct{}

func (infiniteZeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func TestReadDoc_RejectsOversizedDocument(t *testing.T) {
	t.Parallel()

	u, err := url.Parse("mem://oversized.yaml")
	require.NoError(t, err)

	_, err = readDoc(t.Context(), readDocParams{
		docURL:  u,
		logger:  testenv.NewLogger(t),
		storage: oversizedBlobStore{size: assets.MaxFileSizeOpenAPI + 1024},
	})
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.ErrorIs(t, err, oops.ErrPermanent)
	require.Contains(t, err.Error(), fmt.Sprintf("%d MiB", assets.MaxFileSizeOpenAPI>>20))
}

func TestExtractDocumentSpeakeasy_LargestFixturesExtract(t *testing.T) {
	t.Parallel()

	fixtures := []struct {
		name string
		path string
	}{
		{name: "speakeasy-bar", path: filepath.Join("testdata", "speakeasy-bar.yaml")},
		{name: "repo-openapi3", path: filepath.Join("..", "..", "gen", "http", "openapi3.yaml")},
	}

	for _, tc := range fixtures {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			data, err := os.ReadFile(tc.path)
			require.NoError(t, err)

			logger := testenv.NewLogger(t)
			tracer := testenv.NewTracerProvider(t).Tracer("github.com/speakeasy-api/gram/server/internal/openapi")

			start := time.Now()
			extracted, err := extractDocumentSpeakeasy(t.Context(), logger, tracer, data, newBoundsExtractorTask(tc.name, tc.name))
			elapsed := time.Since(start)
			require.NoError(t, err)
			require.NotNil(t, extracted)

			var totalSchemaBytes int
			var maxOpSchemaBytes int
			var validOps int
			for _, op := range extracted.operations {
				if op.def != nil {
					validOps++
					sz := len(op.def.Schema)
					if op.def.ResponseFilter != nil {
						sz += len(op.def.ResponseFilter.Schema)
					}
					totalSchemaBytes += sz
					if sz > maxOpSchemaBytes {
						maxOpSchemaBytes = sz
					}
				}
			}
			t.Logf("%s: file=%d bytes, ops=%d (valid=%d), totalSchema=%d bytes, maxOpSchema=%d bytes, elapsed=%s",
				tc.name, len(data), len(extracted.operations), validOps, totalSchemaBytes, maxOpSchemaBytes, elapsed)
			require.Positive(t, validOps)
		})
	}
}

func TestEncodedJSONStringLen_MatchesStdlib(t *testing.T) {
	t.Parallel()

	samples := []string{
		"",
		"simple-ascii",
		"quotes\"and\\backslashes\n\r\t",
		"control\x00\x08\x0c\x1fchars",
		"html <tag> & \"attr\" > 0",
		"unicode \u2028 line \u2029 para and emoji 🚀",
		"invalid-utf8-\xff-\xfe-end",
	}
	for _, s := range samples {
		encoded, err := json.Marshal(s)
		require.NoError(t, err)
		require.Equal(t, int64(len(encoded)), encodedJSONStringLen(s), "mismatch for %q", s)
	}
}

func TestEncodeParameterSettingsBounded_MatchesMarshalAndEnforcesBudgets(t *testing.T) {
	t.Parallel()

	reqTrue := true
	explodeFalse := false
	entries := []paramSettingsEntry{
		{
			name: "z_param",
			proxy: &OpenapiV3ParameterProxy{
				In:              "query",
				Name:            "z_param",
				Description:     "desc with <html&> \"quotes\"\nline2",
				Required:        &reqTrue,
				Deprecated:      true,
				AllowEmptyValue: true,
				Style:           "form",
				Explode:         &explodeFalse,
			},
		},
		{
			name: "a_param",
			proxy: &OpenapiV3ParameterProxy{
				In:   "header",
				Name: "a_param",
			},
		},
	}

	asMap := map[string]*OpenapiV3ParameterProxy{
		"z_param": entries[0].proxy,
		"a_param": entries[1].proxy,
	}
	want, err := json.Marshal(asMap)
	require.NoError(t, err)

	opBudget := newSchemaBudget(int64(len(want)))
	docBudget := newSchemaBudget(int64(len(want)) + 10)
	got, err := encodeParameterSettingsBounded(entries, opBudget, docBudget)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, int64(0), opBudget.currentRemaining())
	require.Equal(t, int64(10), docBudget.currentRemaining())

	// Exhausting opBudget fails before marshaling and releases prior entry charges.
	tightOp := newSchemaBudget(int64(len(want)) - 1)
	plentyDoc := newSchemaBudget(1 << 20)
	_, err = encodeParameterSettingsBounded(entries, tightOp, plentyDoc)
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), "per-operation")
	require.Equal(t, int64(len(want))-1, tightOp.currentRemaining())
	require.Equal(t, int64(1<<20), plentyDoc.currentRemaining())

	// Exhausting outputBudget fails before marshaling and releases prior entry charges.
	plentyOp := newSchemaBudget(1 << 20)
	tightDoc := newSchemaBudget(int64(len(want)) - 1)
	_, err = encodeParameterSettingsBounded(entries, plentyOp, tightDoc)
	require.ErrorIs(t, err, ErrDocumentLimitExceeded)
	require.Contains(t, err.Error(), "total inlined schema size")
	require.Equal(t, int64(1<<20), plentyOp.currentRemaining())
	require.Equal(t, int64(len(want))-1, tightDoc.currentRemaining())
}

func TestTransformIntegerEnumsBounded_EnforcesBudgetsBeforeExpansion(t *testing.T) {
	t.Parallel()

	var vals strings.Builder
	vals.WriteString(`{"type":"object","properties":{"code":{"type":"integer","enum":[`)
	for i := range 500 {
		if i > 0 {
			vals.WriteByte(',')
		}
		fmt.Fprintf(&vals, "%d", i)
	}
	vals.WriteString(`]}}}`)
	input := []byte(vals.String())
	preLen := int64(len(input))

	// Per-operation growth budget smaller than expanded output fails before expansion.
	opBudget := newSchemaBudget(1024)
	docBudget := newSchemaBudget(preLen + 1<<20)
	require.True(t, docBudget.charge(preLen))
	_, err := transformIntegerEnumsBounded(input, opBudget, docBudget)
	require.ErrorIs(t, err, errOpSchemaLimitExceeded)
	require.Equal(t, int64(1024), opBudget.currentRemaining())
	require.Equal(t, int64(1<<20), docBudget.currentRemaining())

	// Document budget smaller than expanded output fails before expansion.
	opBudget = newSchemaBudget(1 << 20)
	docBudget = newSchemaBudget(preLen + 1024)
	require.True(t, docBudget.charge(preLen))
	_, err = transformIntegerEnumsBounded(input, opBudget, docBudget)
	require.ErrorIs(t, err, errDocSchemaLimitExceeded)
	require.Equal(t, int64(1<<20), opBudget.currentRemaining())
	require.Equal(t, int64(1024), docBudget.currentRemaining())

	// Sufficient budgets succeed and net document budget deduction equals final length.
	const initialDocBudget = int64(1 << 20)
	opBudget = newSchemaBudget(1 << 20)
	docBudget = newSchemaBudget(initialDocBudget)
	require.True(t, docBudget.charge(preLen))
	out, err := transformIntegerEnumsBounded(input, opBudget, docBudget)
	require.NoError(t, err)
	require.Greater(t, int64(len(out)), preLen)
	require.Equal(t, initialDocBudget-int64(len(out)), docBudget.currentRemaining())
}
