package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ettle/strcase"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/speakeasy-api/openapi/hashing"
	"github.com/speakeasy-api/openapi/jsonschema/oas3"
	"github.com/speakeasy-api/openapi/marshaller"
	"github.com/speakeasy-api/openapi/openapi"
	"github.com/speakeasy-api/openapi/pointer"
	"github.com/speakeasy-api/openapi/sequencedmap"
	"github.com/speakeasy-api/openapi/yml"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/inv"
	"github.com/speakeasy-api/gram/server/internal/jsonschema"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/orderedmap"
	"github.com/speakeasy-api/gram/server/internal/toolparams"
	toolsecurity "github.com/speakeasy-api/gram/server/internal/tools/security"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

func parseSpeakeasy(ctx context.Context, tracer trace.Tracer, reader io.Reader) (doc *openapi.OpenAPI, err error) {
	ctx, span := tracer.Start(ctx, "openapiv3.parseSpeakeasy")
	defer func() {
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	doc, _, err = openapi.Unmarshal(ctx, reader, openapi.WithSkipValidation())
	if err != nil {
		return nil, fmt.Errorf("parse document: %w", err)
	}

	return doc, nil
}

// concurrentSchemaCache is a concurrent-safe cache for JSON schemas. It
// stores schemas as serialized bytes so that every lookup returns a fresh,
// independently-mutable schema tree. Sharing the same *JSONSchema pointer
// across goroutines is unsafe: downstream marshalling mutates internal core
// model state, which races when multiple extraction workers touch the same
// cached schema concurrently.
type concurrentSchemaCache struct {
	mu     sync.RWMutex
	docMu  sync.Mutex
	cache  map[string][]byte
	budget *schemaBudget
}

func newConcurrentSchemaCache(cacheBudget *schemaBudget) *concurrentSchemaCache {
	return &concurrentSchemaCache{
		mu:     sync.RWMutex{},
		docMu:  sync.Mutex{},
		cache:  make(map[string][]byte),
		budget: cacheBudget,
	}
}

// withDocLock runs fn while holding docMu, releasing the lock via defer so a
// panic inside fn cannot leave sibling workers deadlocked.
func (c *concurrentSchemaCache) withDocLock(fn func()) {
	c.docMu.Lock()
	defer c.docMu.Unlock()
	fn()
}

func (c *concurrentSchemaCache) has(key string) bool {
	c.mu.RLock()
	_, exists := c.cache[key]
	c.mu.RUnlock()
	return exists
}

func (c *concurrentSchemaCache) get(
	ctx context.Context,
	key string,
	opBudget *schemaBudget,
	docBudget *schemaBudget,
) (*oas3.JSONSchema[oas3.Referenceable], bool, error) {
	c.mu.RLock()
	data, exists := c.cache[key]
	c.mu.RUnlock()
	if !exists {
		return nil, false, nil
	}

	size := int64(len(data))
	if opBudget != nil && !opBudget.charge(size) {
		return nil, false, fmt.Errorf("%w: operation schema exceeded the %d MiB per-operation limit", ErrDocumentLimitExceeded, MaxOperationSchemaBytes>>20)
	}
	if docBudget != nil && !docBudget.charge(size) {
		return nil, false, fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
	}

	var schema oas3.JSONSchema[oas3.Referenceable]
	if _, err := marshaller.Unmarshal(ctx, bytes.NewReader(data), &schema); err != nil {
		return nil, false, fmt.Errorf("unmarshal cached schema: %w", err)
	}
	return &schema, true, nil
}

func (c *concurrentSchemaCache) set(ctx context.Context, key string, val *oas3.JSONSchema[oas3.Referenceable]) error {
	limit, ok := marshalLimitForBudget(MaxOperationSchemaBytes, c.budget)
	if !ok {
		return fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
	}

	buf := newLimitedBytesBuffer(limit)
	ctx = yml.ContextWithConfig(ctx, &yml.Config{OutputFormat: yml.OutputFormatJSON})
	if err := marshaller.Marshal(ctx, val, buf); err != nil {
		if errors.Is(err, errSchemaBufferLimitExceeded) {
			if limit < MaxOperationSchemaBytes {
				return fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
			}
			return fmt.Errorf("%w: inlined schema exceeded the %d MiB per-schema limit", ErrDocumentLimitExceeded, MaxOperationSchemaBytes>>20)
		}
		return fmt.Errorf("marshal schema for cache: %w", err)
	}

	data := buf.Bytes()

	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.cache[key]; exists {
		return nil
	}
	if c.budget != nil && !c.budget.charge(int64(len(data))) {
		return fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
	}
	c.cache[key] = data
	return nil
}

// operationWorkItem represents a single operation to process
type operationWorkItem struct {
	index            int
	path             string
	method           string
	opID             string
	operation        *openapi.Operation
	sharedParameters []*openapi.ReferencedParameter
}

// operationResult represents the result of processing a single operation
type operationResult struct {
	method           string
	path             string
	opID             string
	def              *repo.CreateOpenAPIv3ToolDefinitionParams
	err              error
	deploymentEvents []*repo.LogDeploymentEventParams
}

// errSerializeGlobalSecurity marks a document whose top-level security
// requirement could not be serialized, as opposed to one that failed to parse.
var errSerializeGlobalSecurity = errors.New("serialize global security")

// extractedDocumentSpeakeasy is everything the extractor derives from an
// OpenAPI document before anything is written to the database.
type extractedDocumentSpeakeasy struct {
	// version is the OpenAPI version of the document after any upgrade.
	version string

	// upgradeOutcome is set when an OpenAPI 3.0 to 3.1 upgrade was attempted.
	upgradeOutcome *o11y.Outcome

	// upgradeDuration is how long the upgrade attempt took.
	upgradeDuration time.Duration

	// globalSecurity is the serialized document-level security requirement.
	globalSecurity []byte

	// securitySchemes holds the supported security schemes keyed by their
	// name in components.securitySchemes.
	securitySchemes map[string]*repo.CreateHTTPSecurityParams

	// securitySchemeErrors lists schemes that could not be converted.
	securitySchemeErrors []error

	// defaultServerURL is the server URL tools call unless overridden.
	defaultServerURL *string

	// serverEnvVar is the environment variable that overrides defaultServerURL.
	serverEnvVar string

	// operations holds one result per non-deprecated operation, in document
	// order.
	operations []operationResult
}

// extractDocumentSpeakeasy converts an OpenAPI document into tool
// definitions and security schemes without touching the database.
func extractDocumentSpeakeasy(
	ctx context.Context,
	logger *slog.Logger,
	tracer trace.Tracer,
	data []byte,
	task ToolExtractorTask,
) (extracted *extractedDocumentSpeakeasy, err error) {
	defer func() {
		if r := recover(); r != nil {
			panicErr := fmt.Errorf("openapi extraction panicked: %v", r)
			logger.ErrorContext(ctx, "openapi extractor panicked",
				attr.SlogError(panicErr),
				attr.SlogErrorStack(string(debug.Stack())),
			)
			extracted = nil
			err = panicErr
		}
	}()

	docInfo := task.DocInfo

	doc, err := parseSpeakeasy(ctx, tracer, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}

	upgradeStart := time.Now()
	upgradeResult, err := upgradeOpenAPI30To31Speakeasy(ctx, doc)
	upgradeDuration := time.Since(upgradeStart)
	var upgradeOutcome *o11y.Outcome
	if err != nil {
		upgradeOutcome = pointer.From(o11y.OutcomeFailure)
		logger.ErrorContext(ctx, "Unable to upgrade OpenAPI v3.0 document to v3.1. Proceeding with v3.0 document.", attr.SlogEvent("openapi-upgrade:error"))
		logger.ErrorContext(ctx, err.Error(), attr.SlogEvent("openapi-upgrade:error"))
	} else {
		doc = upgradeResult.Document

		if upgradeResult.Upgraded {
			upgradeOutcome = pointer.From(o11y.OutcomeSuccess)
		}

		if len(upgradeResult.Issues) > 0 {
			msg := fmt.Sprintf("Found %d issues upgrading OpenAPI v3.0 document to v3.1", len(upgradeResult.Issues))
			logger.ErrorContext(ctx, msg, attr.SlogEvent("openapi-upgrade:error"))
			for i, issue := range upgradeResult.Issues {
				if i >= 30 {
					break
				}
				logger.ErrorContext(ctx, issue.Error(), attr.SlogEvent("openapi-upgrade:error"))
			}
		}
	}

	globalSecurity, err := serializeSecuritySpeakeasy(doc.GetSecurity())
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errSerializeGlobalSecurity, err)
	}

	securitySchemes, skippedSecuritySchemes, securitySchemeErrors := extractSecuritySchemesSpeakeasy(ctx, logger, docInfo, doc, task)

	globalServerEnvVar := strcase.ToSNAKE(string(docInfo.Slug) + "_SERVER_URL")
	globalDefaultServer := extractDefaultServerSpeakeasy(ctx, logger, docInfo, doc.GetServers())

	cacheBudget := newSchemaBudget(MaxTotalInlinedSchemaBytes)
	materializationBudget := newSchemaBudget(MaxTotalInlinedSchemaBytes)
	outputBudget := newSchemaBudget(MaxTotalInlinedSchemaBytes)
	schemaCache := newConcurrentSchemaCache(cacheBudget)

	var workItems []operationWorkItem
	pathCount := 0
	totalOperationCount := 0
	for path, pi := range doc.Paths.All() {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("extract document paths: %w", err)
		}
		pathCount++
		if pathCount > MaxPathsPerDocument {
			return nil, fmt.Errorf("%w: document contains more than %d paths", ErrDocumentLimitExceeded, MaxPathsPerDocument)
		}

		_, err := pi.Resolve(ctx, openapi.ResolveOptions{
			TargetLocation:      "/",
			RootDocument:        doc,
			DisableExternalRefs: true,
			SkipValidation:      true,
		})
		if err != nil {
			evt := attr.SlogEvent("openapi:error")
			msg := fmt.Sprintf(
				"%s: %s %s",
				docInfo.Name,
				"error resolving path",
				err.Error(),
			)

			logger.ErrorContext(ctx, msg, evt)
			continue
		}

		pathItem := pi.GetObject()

		for _, nonToolOp := range []*openapi.Operation{pathItem.Options(), pathItem.Trace()} {
			if nonToolOp != nil {
				totalOperationCount++
				if totalOperationCount > MaxOperationsPerDocument {
					return nil, fmt.Errorf("%w: document contains more than %d operations", ErrDocumentLimitExceeded, MaxOperationsPerDocument)
				}
			}
		}

		ops := []operationMetadata[openapi.Operation]{
			{method: "GET", operation: pathItem.Get(), path: path},
			{method: "POST", operation: pathItem.Post(), path: path},
			{method: "PUT", operation: pathItem.Put(), path: path},
			{method: "DELETE", operation: pathItem.Delete(), path: path},
			{method: "HEAD", operation: pathItem.Head(), path: path},
			{method: "PATCH", operation: pathItem.Patch(), path: path},
		}

		sharedParameters := pathItem.GetParameters()

		for _, op := range ops {
			if op.operation == nil {
				continue
			}
			totalOperationCount++
			if totalOperationCount > MaxOperationsPerDocument {
				return nil, fmt.Errorf("%w: document contains more than %d operations", ErrDocumentLimitExceeded, MaxOperationsPerDocument)
			}

			opID := op.operation.GetOperationID()
			if opID == "" {
				opID = fmt.Sprintf("%s_%s", op.method, path)
			}

			// Skip deprecated operations - they shouldn't be exposed as tools
			if op.operation.Deprecated != nil && *op.operation.Deprecated {
				logger.InfoContext(ctx,
					fmt.Sprintf("%s: %s: skipping deprecated operation", docInfo.Name, opID),
					attr.SlogEvent("openapi:deprecated-operation-skipped"),
				)
				continue
			}

			workItems = append(workItems, operationWorkItem{
				index:            len(workItems),
				path:             path,
				method:           op.method,
				opID:             opID,
				operation:        op.operation,
				sharedParameters: sharedParameters,
			})
		}
	}

	numWorkers := runtime.GOMAXPROCS(0)
	workChan := make(chan operationWorkItem, len(workItems))
	results := make([]operationResult, len(workItems))

	extractCtx, cancelExtract := context.WithCancelCause(ctx)
	defer cancelExtract(nil)

	var fatalMu sync.Mutex
	var fatalErr error
	recordFatal := func(err error) {
		fatalMu.Lock()
		if fatalErr == nil {
			fatalErr = err
		}
		fatalMu.Unlock()
		cancelExtract(err)
	}

	var wg sync.WaitGroup
	for range numWorkers {
		wg.Go(func() {
			for item := range workChan {
				if extractCtx.Err() != nil {
					return
				}

				if stop := func() (shouldStop bool) {
					defer func() {
						if r := recover(); r != nil {
							panicErr := fmt.Errorf("openapi extraction panicked on operation %s: %v", item.opID, r)
							logger.ErrorContext(extractCtx, "openapi extractor worker panicked",
								attr.SlogOpenAPIOperationID(item.opID),
								attr.SlogError(panicErr),
								attr.SlogErrorStack(string(debug.Stack())),
							)
							recordFatal(panicErr)
							shouldStop = true
						}
					}()

					// TODO: Currently ignoring servers at path item level until we
					// figure out how to name env variable

					opTask := operationTask[
						openapi.Operation,
						openapi.ReferencedParameter,
					]{
						extractTask:            task,
						method:                 item.method,
						path:                   item.path,
						opID:                   item.opID,
						operation:              item.operation,
						sharedParameters:       item.sharedParameters,
						globalSecurity:         globalSecurity,
						securitySchemes:        securitySchemes,
						skippedSecuritySchemes: skippedSecuritySchemes,
						serverEnvVar:           globalServerEnvVar,
						defaultServer:          globalDefaultServer,
					}

					def, events, err := extractToolDefSpeakeasy(
						extractCtx,
						logger,
						doc,
						schemaCache,
						materializationBudget,
						outputBudget,
						opTask,
					)
					if err != nil {
						if isFatalExtractionError(err) {
							recordFatal(err)
							return true
						}

						if task.OnOperationSkipped != nil {
							task.OnOperationSkipped(err)
						}
						logger.WarnContext(extractCtx,
							fmt.Sprintf(
								"%s: %s: skipped operation due to error: %s",
								docInfo.Name,
								item.opID,
								err.Error(),
							),
						)

						results[item.index] = operationResult{
							method:           item.method,
							path:             item.path,
							opID:             item.opID,
							def:              nil,
							err:              err,
							deploymentEvents: events,
						}
						return false
					}

					results[item.index] = operationResult{
						method:           item.method,
						path:             item.path,
						opID:             item.opID,
						def:              &def,
						err:              nil,
						deploymentEvents: events,
					}
					return false
				}(); stop {
					return
				}
			}
		})
	}

	for _, item := range workItems {
		workChan <- item
	}
	close(workChan)
	wg.Wait()

	if fatalErr != nil {
		return nil, fatalErr
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("extract document: %w", err)
	}

	return &extractedDocumentSpeakeasy{
		version:              doc.OpenAPI,
		upgradeOutcome:       upgradeOutcome,
		upgradeDuration:      upgradeDuration,
		globalSecurity:       globalSecurity,
		securitySchemes:      securitySchemes,
		securitySchemeErrors: securitySchemeErrors,
		defaultServerURL:     globalDefaultServer,
		serverEnvVar:         globalServerEnvVar,
		operations:           results,
	}, nil
}

// isFatalExtractionError reports whether an error from one operation must fail
// extraction of the whole document rather than skipping only that operation.
func isFatalExtractionError(err error) bool {
	return errors.Is(err, ErrDocumentLimitExceeded) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled)
}

func (p *ToolExtractor) doSpeakeasy(
	ctx context.Context,
	logger *slog.Logger,
	tracer trace.Tracer,
	tx *repo.Queries,
	data []byte,
	task ToolExtractorTask,
) (*ToolExtractorResult, error) {
	docInfo := task.DocInfo

	logger.InfoContext(ctx, fmt.Sprintf("[%s] processing OpenAPI source", docInfo.Name))

	extracted, err := extractDocumentSpeakeasy(ctx, logger, tracer, data, task)
	switch {
	case errors.Is(err, ErrDocumentLimitExceeded):
		return nil, oops.E(oops.CodeInvalid, oops.Permanent(err), "%s: %s", docInfo.Name, err.Error()).LogWarn(ctx, logger)
	case errors.Is(err, errSerializeGlobalSecurity):
		return nil, oops.E(oops.CodeUnexpected, oops.Permanent(err), "error serializing global security").LogError(ctx, logger)
	case err != nil:
		return nil, oops.E(oops.CodeUnexpected, oops.Permanent(err), "error opening openapi document.\n%s", err.Error()).LogError(ctx, logger)
	}

	for _, err := range extracted.securitySchemeErrors {
		_ = oops.E(oops.CodeUnexpected, err, "%s: error parsing security schemes: %s", docInfo.Name, err.Error()).LogError(ctx, logger)
	}

	for _, scheme := range extracted.securitySchemes {
		if _, err := tx.CreateHTTPSecurity(ctx, *scheme); err != nil {
			return nil, oops.E(oops.CodeUnexpected, oops.Permanent(err), "%s: error writing security scheme: %s", docInfo.Name, err.Error()).LogError(ctx, logger)
		}
	}

	var writeErrCount int
	var writeErr error
	var toolCount, toolSkippedCount int
	for _, result := range extracted.operations {
		for _, event := range result.deploymentEvents {
			if err := tx.LogDeploymentEvent(ctx, *event); err != nil {
				msg := "failed to log deployment event"
				logger.ErrorContext(ctx, msg, attr.SlogError(err))
			}
		}

		if result.err != nil {
			toolSkippedCount++
			continue
		}

		if _, err := tx.CreateOpenAPIv3ToolDefinition(
			ctx,
			*result.def,
		); err != nil {
			if pgErr, ok := errors.AsType[*pgconn.PgError](err); ok {
				// Special logging for path constraint violations
				if pgErr.ConstraintName == "http_tool_definitions_path_check" {
					logger.ErrorContext(
						ctx,
						"path exceeds 2000 character limit",
						attr.SlogEvent("openapi:error:path-too-long"),
						attr.SlogOpenAPIOperationID(result.def.Openapiv3Operation.String),
						attr.SlogOpenAPIPath(result.def.Path),
						attr.SlogValueInt(len(result.def.Path)),
						attr.SlogOpenAPIMethod(result.def.HttpMethod),
					)
				}
				err = fmt.Errorf(
					"%s: %s %s (SQLSTATE %s)",
					docInfo.Name,
					pgErr.Message,
					pgErr.Detail,
					pgErr.Code,
				)
			}
			// Only capture the first error as the rest will just be transaction
			// aborted errors
			if writeErr == nil {
				writeErr = err
			}
			writeErrCount++
			continue
		}

		toolCount++
	}

	if writeErrCount > 0 {
		err := oops.Permanent(fmt.Errorf("%s: error writing tools definitions: %w", docInfo.Name, writeErr))
		return nil, oops.E(oops.CodeUnexpected, err, "failed to save %d tool definitions", writeErrCount).LogError(ctx, logger)
	}

	logger.InfoContext(ctx, fmt.Sprintf("[%s] processed OpenAPI source: %d tools created, %d tools skipped", docInfo.Name, toolCount, toolSkippedCount))

	return &ToolExtractorResult{
		DocumentVersion:         extracted.version,
		DocumentUpgrade:         extracted.upgradeOutcome,
		DocumentUpgradeDuration: extracted.upgradeDuration,
	}, nil
}

// operationOptsOutOfSecurity reports whether op declares an explicit, empty
// security list (`security: []`), as opposed to omitting security.
func operationOptsOutOfSecurity(op *openapi.Operation) bool {
	return op.GetCore().Security.Present && len(op.GetSecurity()) == 0
}

// gatewayOwnedParameters returns the header and query parameter names that
// belong to the gateway for an operation with the serialized security
// requirements security: the reserved headers and the parameters that its API
// key security schemes place credentials in.
func gatewayOwnedParameters(security []byte, schemes map[string]*repo.CreateHTTPSecurityParams, skipped map[string]skippedSecurityScheme) (*toolparams.GatewayOwned, error) {
	owned := toolparams.NewGatewayOwned()
	keys, _, err := toolsecurity.ParseHTTPToolSecurityKeys(security)
	if err != nil {
		return nil, fmt.Errorf("parse security requirements: %w", err)
	}
	for _, key := range keys {
		if scheme := schemes[key]; scheme != nil && scheme.Type.String == "apiKey" {
			owned.AddAPIKey(scheme.InPlacement.String, scheme.Name.String)
			continue
		}
		if scheme, ok := skipped[key]; ok && scheme.apiKeyName != "" {
			owned.AddAPIKey(scheme.apiKeyIn, scheme.apiKeyName)
		}
	}
	return owned, nil
}

// skippedSecurityScheme is a security scheme skipped because its key, or a
// variable name derived from it, is outside constants.VariableNamePattern.
type skippedSecurityScheme struct {
	// apiKeyIn is where an apiKey scheme carries its credential. It is empty
	// for other scheme types.
	apiKeyIn string

	// apiKeyName is the parameter that carries an apiKey scheme's credential.
	// It is empty for other scheme types.
	apiKeyName string
}

// newSkippedSecurityScheme records the credential carrier of a skipped
// scheme, so operations still treat that parameter as a credential.
func newSkippedSecurityScheme(sec *openapi.SecurityScheme) skippedSecurityScheme {
	if sec.GetType() != openapi.SecuritySchemeTypeAPIKey {
		return skippedSecurityScheme{apiKeyIn: "", apiKeyName: ""}
	}
	return skippedSecurityScheme{apiKeyIn: sec.GetIn().String(), apiKeyName: sec.GetName()}
}

func serializeSecuritySpeakeasy(security []*openapi.SecurityRequirement) ([]byte, error) {
	if len(security) == 0 {
		return nil, nil
	}

	acc := make([]map[string][]string, 0, len(security))
	for _, group := range security {
		containsEmptyRequirement := group.Len() == 0
		if containsEmptyRequirement {
			acc = append(acc, make(map[string][]string))
			continue
		}

		req := make(map[string][]string, group.Len())
		for key, val := range group.All() {
			req[key] = append([]string{}, val...)
		}

		acc = append(acc, req)
	}

	bs, err := json.Marshal(acc)
	if err != nil {
		return nil, fmt.Errorf("error serializing security requirements: %w", err)
	}

	return bs, nil
}

// withoutSkippedSecuritySchemes removes from a serialized security
// requirement list every alternative that needs a skipped scheme, so a tool
// never carries a requirement it has no credentials for. When every
// alternative needs a skipped scheme, the operation is skipped instead. A list
// with no alternatives, or no skipped schemes, is returned unchanged.
func withoutSkippedSecuritySchemes(security []byte, skipped map[string]skippedSecurityScheme) ([]byte, error) {
	if len(skipped) == 0 || len(security) == 0 {
		return security, nil
	}

	var alternatives []map[string][]string
	if err := json.Unmarshal(security, &alternatives); err != nil {
		return nil, fmt.Errorf("read operation security: %w", err)
	}
	if len(alternatives) == 0 {
		return security, nil
	}

	kept := slices.DeleteFunc(slices.Clone(alternatives), func(alternative map[string][]string) bool {
		for key := range alternative {
			if _, ok := skipped[key]; ok {
				return true
			}
		}
		return false
	})
	if len(kept) == len(alternatives) {
		return security, nil
	}
	if len(kept) == 0 {
		return nil, tagError("security-scheme-skipped", "every security requirement of the operation needs a skipped security scheme")
	}

	bs, err := json.Marshal(kept)
	if err != nil {
		return nil, fmt.Errorf("write operation security: %w", err)
	}
	return bs, nil
}

// extractSecuritySchemesSpeakeasy converts the document's security schemes.
// It also returns the schemes skipped because their key or a variable name
// derived from it is outside constants.VariableNamePattern.
func extractSecuritySchemesSpeakeasy(ctx context.Context, logger *slog.Logger, docInfo *types.OpenAPIv3DeploymentAsset, doc *openapi.OpenAPI, task ToolExtractorTask) (map[string]*repo.CreateHTTPSecurityParams, map[string]skippedSecurityScheme, []error) {
	slug := string(task.DocInfo.Slug)

	if doc.Components == nil || doc.Components.SecuritySchemes == nil || doc.Components.SecuritySchemes.Len() == 0 {
		return nil, nil, nil
	}

	var errs []error
	skippedKeys := make(map[string]skippedSecurityScheme)

	res := make(map[string]*repo.CreateHTTPSecurityParams)
	for key, s := range doc.GetComponents().GetSecuritySchemes().All() {
		_, err := s.Resolve(ctx, openapi.ResolveOptions{
			TargetLocation:      "/",
			RootDocument:        doc,
			DisableExternalRefs: true,
			SkipValidation:      true,
		})
		if err != nil {
			logger.ErrorContext(ctx, fmt.Sprintf("%s: %s %s", docInfo.Name, "error resolving security scheme", err.Error()), attr.SlogEvent("openapi:error"))
			continue
		}
		sec := s.GetObject()

		line, col := sec.GetRootNodeLine(), sec.GetRootNodeColumn()

		// The key names the scheme in tool security requirements and is part
		// of every variable name derived from it. A key outside the variable
		// name grammar skips the scheme: the rest of the document still
		// deploys, operations drop the security alternatives that need it, and
		// the deployment logs name the skipped scheme.
		if !constants.VariableNamePatternRE.MatchString(key) {
			skippedKeys[key] = newSkippedSecurityScheme(sec)
			errs = append(errs, fmt.Errorf("%q (%d:%d) skipping security scheme: key %s", key, line, col, constants.VariableNameMessage))
			continue
		}

		var envvars []string
		var oauthTypes []string
		var oauthFlows []byte

		switch sec.GetType() {
		case openapi.SecuritySchemeTypeAPIKey:
			envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key))
		case openapi.SecuritySchemeTypeHTTP:
			switch strings.ToLower(sec.GetScheme()) {
			case "bearer":
				envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key))
			case "basic":
				envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key+"_USERNAME"))
				envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key+"_PASSWORD"))
			default:
				errs = append(errs, fmt.Errorf("%s (%d:%d) unsupported http security scheme: %s", key, line, col, sec.GetScheme()))
				continue
			}
		case openapi.SecuritySchemeTypeOpenIDConnect:
			envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key+"_ACCESS_TOKEN"))
		case openapi.SecuritySchemeTypeOAuth2:
			if sec.GetFlows() != nil {
				if sec.GetFlows().AuthorizationCode != nil || sec.GetFlows().ClientCredentials != nil || sec.GetFlows().Implicit != nil {
					envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key+"_ACCESS_TOKEN"))
				}

				if sec.GetFlows().ClientCredentials != nil {
					oauthTypes = append(oauthTypes, "client_credentials")
					envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key+"_CLIENT_SECRET"))
					envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key+"_CLIENT_ID"))
					envvars = append(envvars, strcase.ToSNAKE(slug+"_"+key+"_TOKEN_URL"))
				}

				if sec.GetFlows().Implicit != nil {
					oauthTypes = append(oauthTypes, "implicit")
				}

				if sec.GetFlows().AuthorizationCode != nil {
					oauthTypes = append(oauthTypes, "authorization_code")
				}

				var flowBuf bytes.Buffer
				ctx = yml.ContextWithConfig(ctx, &yml.Config{
					OutputFormat: yml.OutputFormatJSON,
				})
				if err := marshaller.Marshal(ctx, sec.GetFlows(), &flowBuf); err != nil {
					errs = append(errs, fmt.Errorf("%s (%d:%d) error serializing oauth2 flows: %w", key, line, col, err))
					continue
				} else {
					oauthFlows = flowBuf.Bytes()
				}
			}
			if len(oauthTypes) == 0 {
				errs = append(errs, fmt.Errorf("%s (%d:%d) unsupported oauth2 security scheme: no supported flows found", key, line, col))
				continue
			}
		default:
			errs = append(errs, fmt.Errorf("%s (%d:%d) unsupported security scheme type: %s", key, line, col, sec.GetType()))
			continue
		}

		if invalid := slices.DeleteFunc(slices.Clone(envvars), constants.VariableNamePatternRE.MatchString); len(invalid) > 0 {
			skippedKeys[key] = newSkippedSecurityScheme(sec)
			errs = append(errs, fmt.Errorf("%s (%d:%d) skipping security scheme: variable names %q %s", key, line, col, invalid, constants.VariableNameMessage))
			continue
		}

		res[key] = &repo.CreateHTTPSecurityParams{
			Key:                 key,
			DeploymentID:        task.DeploymentID,
			ProjectID:           uuid.NullUUID{UUID: task.ProjectID, Valid: task.ProjectID != uuid.Nil},
			Openapiv3DocumentID: uuid.NullUUID{UUID: task.DocumentID, Valid: task.DocumentID != uuid.Nil},
			Type:                conv.ToPGText(sec.GetType().String()),
			Name:                conv.ToPGTextEmpty(sec.GetName()),
			InPlacement:         conv.ToPGTextEmpty(sec.GetIn().String()),
			Scheme:              conv.ToPGTextEmpty(strings.ToLower(sec.GetScheme())),
			// No real reason to store this since it's purely for documentation
			// purposes and we should eventually drop the DB column. Setting it
			// to NULL.
			BearerFormat: pgtype.Text{String: "", Valid: false},
			EnvVariables: envvars,
			OauthTypes:   oauthTypes,
			OauthFlows:   oauthFlows,
		}
	}

	return res, skippedKeys, errs
}

func extractDefaultServerSpeakeasy(ctx context.Context, logger *slog.Logger, docInfo *types.OpenAPIv3DeploymentAsset, servers []*openapi.Server) *string {
	for _, server := range servers {
		line, col := server.GetRootNodeLine(), server.GetRootNodeColumn()

		if server.GetVariables().Len() == 0 {
			if server.URL == "" {
				message := fmt.Sprintf("%s: skipping empty server url [%d:%d]", docInfo.Name, line, col)
				logger.WarnContext(ctx, message)
				continue
			}

			u, err := url.Parse(server.URL)
			if err != nil {
				_ = oops.E(oops.CodeUnauthorized, err, "%s: %s: skipping server due to malformed url [%d:%d]: %s", docInfo.Name, server.URL, line, col, err.Error()).LogError(ctx, logger)
				continue
			}

			if u.Scheme != "https" {
				message := fmt.Sprintf("%s: %s: skipping non-https server url [%d:%d]", docInfo.Name, server.URL, line, col)
				logger.WarnContext(ctx, message)
				continue
			}

			return &server.URL
		}
	}

	return nil
}

func extractToolDefSpeakeasy(ctx context.Context, logger *slog.Logger, doc *openapi.OpenAPI, schemaCache *concurrentSchemaCache, materializationBudget *schemaBudget, outputBudget *schemaBudget, task operationTask[openapi.Operation, openapi.ReferencedParameter]) (repo.CreateOpenAPIv3ToolDefinitionParams, []*repo.LogDeploymentEventParams, error) {
	empty := repo.CreateOpenAPIv3ToolDefinitionParams{} //nolint:exhaustruct_v5 //empty struct
	opMaterializationBudget := newSchemaBudget(MaxOperationSchemaBytes)

	var deploymentEvents []*repo.LogDeploymentEventParams

	projectID := task.extractTask.ProjectID
	deploymentID := task.extractTask.DeploymentID
	openapiDocID := task.extractTask.DocumentID
	docInfo := task.extractTask.DocInfo
	method := task.method
	path := task.path
	opID := task.opID
	op := task.operation
	sharedParameters := task.sharedParameters
	globalSecurity := task.globalSecurity
	serverEnvVar := task.serverEnvVar
	defaultServer := task.defaultServer
	if err := inv.Check("toolDefFromOpenAPIv3",
		"project id set", projectID != uuid.Nil,
		"deployment id set", deploymentID != uuid.Nil,
		"openapi doc id set", openapiDocID != uuid.Nil,
		"doc info set", docInfo != nil && docInfo.Name != "" && docInfo.Slug != "",
		"op id set", opID != "",
		"method set", method != "",
		"path set", path != "",
		"operation set", op != nil,
		"server env var set", serverEnvVar != "",
	); err != nil {
		return empty, deploymentEvents, tagError("invariants-violated", "not enough information to create tool definition: %w", err)
	}

	if len(op.Servers) > 0 {
		return empty, deploymentEvents, tagError("op-servers", "per-operation servers are not currently supported [line: %d]", op.GetCore().Servers.GetKeyNodeOrRootLine(op.GetRootNode()))
	}

	defs := sequencedmap.New[string, *oas3.JSONSchema[oas3.Referenceable]]()

	var bodyResult capturedRequestBodySpeakeasy

	if op.RequestBody != nil {
		var requestBody *openapi.RequestBody
		var err error
		schemaCache.withDocLock(func() {
			_, err = op.GetRequestBody().Resolve(ctx, openapi.ResolveOptions{
				TargetLocation:      "/",
				RootDocument:        doc,
				DisableExternalRefs: true,
				SkipValidation:      true,
			})
			requestBody = op.GetRequestBody().GetObject()
		})
		if err != nil {
			return empty, deploymentEvents, fmt.Errorf("error resolving request body: %w", err)
		}
		if requestBody.GetContent().Len() > 1 {
			deploymentEvents = append(deploymentEvents, &repo.LogDeploymentEventParams{
				DeploymentID:   deploymentID,
				ProjectID:      projectID,
				Event:          "deployment:warning",
				Message:        fmt.Sprintf("%s: %s: only one request body content type processed for operation", docInfo.Name, opID),
				AttachmentID:   uuid.NullUUID{UUID: openapiDocID, Valid: openapiDocID != uuid.Nil},
				AttachmentType: conv.ToPGText("openapi"),
			})
		}

		bodyResult, err = captureRequestBodySpeakeasy(ctx, doc, schemaCache, opMaterializationBudget, materializationBudget, requestBody)
		if err != nil {
			return empty, deploymentEvents, fmt.Errorf("error parsing request body: %w", err)
		}
	}

	security, err := serializeSecuritySpeakeasy(op.GetSecurity())
	if err != nil {
		loc := "-"
		node := op.GetCore().Security.GetKeyNodeOrRoot(op.GetRootNode())
		if node != nil {
			loc = fmt.Sprintf("%d:%d", node.Line, node.Column)
		}

		return empty, deploymentEvents, fmt.Errorf("error serializing operation security [%s]: %w", loc, err)
	}

	// An operation that omits `security` inherits the document's security. An
	// operation that declares `security: []` opts out of it: the tool stores an
	// empty requirement list, so it carries no credentials and has no
	// credential carriers.
	switch {
	case operationOptsOutOfSecurity(op):
		security = []byte("[]")
	case len(security) == 0:
		security = globalSecurity
	}

	// Header and query parameters that belong to the gateway (reserved headers
	// and the carriers of the operation's API key security schemes) are left
	// out of the tool input schema and parameter settings: the gateway supplies
	// or refuses them, so callers are never asked for them.
	// The carriers come from every alternative the document declares,
	// including the ones dropped below, so a credential parameter of a
	// dropped alternative never becomes a tool input.
	owned, err := gatewayOwnedParameters(security, task.securitySchemes, task.skippedSecuritySchemes)
	if err != nil {
		return empty, deploymentEvents, fmt.Errorf("error reading operation security: %w", err)
	}

	security, err = withoutSkippedSecuritySchemes(security, task.skippedSecuritySchemes)
	if err != nil {
		return empty, deploymentEvents, err
	}

	headerParams := orderedmap.New[string, *openapi.Parameter]()
	queryParams := orderedmap.New[string, *openapi.Parameter]()
	pathParams := orderedmap.New[string, *openapi.Parameter]()
	ownedParamsRemoved := false

	for _, p := range append(sharedParameters, op.Parameters...) {
		var param *openapi.Parameter
		var err error
		schemaCache.withDocLock(func() {
			_, err = p.Resolve(ctx, openapi.ResolveOptions{
				TargetLocation:      "/",
				RootDocument:        doc,
				DisableExternalRefs: true,
				SkipValidation:      true,
			})
			param = p.GetObject()
		})
		if err != nil {
			return empty, deploymentEvents, fmt.Errorf("error resolving parameter: %w", err)
		}

		switch param.GetIn() {
		case openapi.ParameterInHeader:
			if owned.Header(param.Name) {
				ownedParamsRemoved = true
				continue
			}
			headerParams.Set(param.Name, param)
		case openapi.ParameterInPath:
			pathParams.Set(param.Name, param)
		case openapi.ParameterInQuery:
			if owned.Query(param.Name) {
				ownedParamsRemoved = true
				continue
			}
			queryParams.Set(param.Name, param)
		default:
			continue
		}
	}

	schema := &oas3.Schema{
		Type:                 oas3.NewTypeFromString("object"),
		Properties:           sequencedmap.New[string, *oas3.JSONSchema[oas3.Referenceable]](),
		AdditionalProperties: oas3.NewJSONSchemaFromBool(false),
	}

	headerSchema, headerSettings, d, err := captureParametersSpeakeasy(ctx, logger, doc, schemaCache, opMaterializationBudget, materializationBudget, outputBudget, slices.Collect(headerParams.Values()))
	if err != nil {
		return empty, deploymentEvents, fmt.Errorf("error collecting header parameters: %w", err)
	}
	mergeDefs(ctx, logger, defs, d)

	querySchema, querySettings, d, err := captureParametersSpeakeasy(ctx, logger, doc, schemaCache, opMaterializationBudget, materializationBudget, outputBudget, slices.Collect(queryParams.Values()))
	if err != nil {
		return empty, deploymentEvents, fmt.Errorf("error collecting query parameters: %w", err)
	}
	mergeDefs(ctx, logger, defs, d)

	pathSchema, pathSettings, d, err := captureParametersSpeakeasy(ctx, logger, doc, schemaCache, opMaterializationBudget, materializationBudget, outputBudget, slices.Collect(pathParams.Values()))
	if err != nil {
		return empty, deploymentEvents, fmt.Errorf("error collecting path parameters: %w", err)
	}
	mergeDefs(ctx, logger, defs, d)

	addParametersToSchema(schema, sequencedmap.New(sequencedmap.NewElem("pathParameters", pathSchema), sequencedmap.NewElem("headerParameters", headerSchema), sequencedmap.NewElem("queryParameters", querySchema)))

	var requestContentType *string
	if bodyResult.valid {
		schema.Properties.Set("body", bodyResult.schema)
		if bodyResult.required {
			schema.Required = append(schema.Required, "body")
		}
		requestContentType = &bodyResult.contentType
		mergeDefs(ctx, logger, defs, bodyResult.defs)
	}

	descriptor := parseToolDescriptor(ctx, logger, docInfo, opID, operation{
		summary:               op.GetSummary(),
		description:           op.GetDescription(),
		gramExtension:         op.GetExtensions().GetOrZero("x-gram"),
		speakeasyMCPExtension: op.GetExtensions().GetOrZero("x-speakeasy-mcp"),
	})

	if defs.Len() > 0 {
		schema.Defs = defs
	}

	responseFilter, responseFilterSchema, err := getResponseFilterSpeakeasy(ctx, logger, doc, schemaCache, opMaterializationBudget, materializationBudget, outputBudget, op, descriptor.responseFilterType)
	if err != nil {
		return empty, deploymentEvents, fmt.Errorf("error getting response filter: %w", err)
	}
	if responseFilterSchema != nil {
		schema.Properties.Set("responseFilter", responseFilterSchema)
	}

	// An operation whose only inputs belong to the gateway keeps a closed,
	// empty input schema, so calls to it are still validated.
	var schemaBytes []byte
	if schema.Properties.Len() > 0 || ownedParamsRemoved {
		marshalLimit, ok := marshalLimitForBudget(MaxOperationSchemaBytes, outputBudget)
		if !ok {
			return empty, deploymentEvents, fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
		}

		boundedBuf := newLimitedBytesBuffer(marshalLimit)
		ctx = yml.ContextWithConfig(ctx, &yml.Config{
			OutputFormat: yml.OutputFormatJSON,
		})
		err = marshaller.Marshal(ctx, oas3.NewJSONSchemaFromSchema[oas3.Referenceable](schema), boundedBuf)
		if err != nil {
			if errors.Is(err, errSchemaBufferLimitExceeded) {
				if marshalLimit < MaxOperationSchemaBytes {
					return empty, deploymentEvents, fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
				}
				return empty, deploymentEvents, fmt.Errorf("%w: operation %s schema exceeded the %d MiB per-operation limit", ErrDocumentLimitExceeded, opID, MaxOperationSchemaBytes>>20)
			}
			return empty, deploymentEvents, fmt.Errorf("error serializing operation schema: %w", err)
		}

		// Validate the generated JSON schema
		if err := jsonschema.IsValidJSONSchema(boundedBuf.Bytes()); err != nil {
			return empty, deploymentEvents, fmt.Errorf("invalid tool input schema for operation %s: %w", opID, err)
		}

		preBytes := boundedBuf.Bytes()
		preLen := int64(len(preBytes))
		if outputBudget != nil && !outputBudget.charge(preLen) {
			return empty, deploymentEvents, fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
		}

		// Hack: rewrite integer enums to anyOf/const for Anti-Gravity compat. See integer_enum.go.
		opGrowthBudget := newSchemaBudget(MaxOperationSchemaBytes - preLen)
		schemaBytes, err = transformIntegerEnumsBounded(preBytes, opGrowthBudget, outputBudget)
		if err != nil {
			if outputBudget != nil {
				outputBudget.release(preLen)
			}
			if errors.Is(err, errDocSchemaLimitExceeded) {
				return empty, deploymentEvents, fmt.Errorf("%w: total inlined schema size exceeded the %d MiB limit", ErrDocumentLimitExceeded, MaxTotalInlinedSchemaBytes>>20)
			}
			return empty, deploymentEvents, fmt.Errorf("%w: operation %s schema exceeded the %d MiB per-operation limit", ErrDocumentLimitExceeded, opID, MaxOperationSchemaBytes>>20)
		}
	}

	if len(op.Servers) > 0 {
		serverEnvVar = strcase.ToSNAKE(fmt.Sprintf("%s_%s_SERVER_URL", docInfo.Slug, opID))
		defaultServer = extractDefaultServerSpeakeasy(ctx, logger, docInfo, op.GetServers())
	}

	var confirm *string
	if descriptor.confirm != nil {
		confirm = new(string(*descriptor.confirm))
	}

	tags := op.Tags
	if tags == nil {
		tags = []string{}
	}

	toolURN := urn.NewTool(urn.ToolKindHTTP, string(docInfo.Slug), descriptor.name)
	if err := toolURN.Validate(); err != nil {
		return empty, deploymentEvents, fmt.Errorf("invalid tool urn: %w", err)
	}

	return repo.CreateOpenAPIv3ToolDefinitionParams{
		ProjectID:           projectID,
		DeploymentID:        deploymentID,
		Openapiv3DocumentID: uuid.NullUUID{UUID: openapiDocID, Valid: openapiDocID != uuid.Nil},
		ToolUrn:             toolURN,
		Security:            security,
		Path:                path,
		HttpMethod:          strings.ToUpper(method),
		Openapiv3Operation:  conv.ToPGText(truncateWithHash(opID, 255)),
		Name:                descriptor.name,
		UntruncatedName:     conv.ToPGTextEmpty(descriptor.untruncatedName),
		Tags:                tags,
		Summary:             descriptor.summary,
		Description:         descriptor.description,
		Confirm:             conv.PtrToPGTextEmpty(confirm),
		ConfirmPrompt:       conv.PtrToPGTextEmpty(descriptor.confirmPrompt),
		OriginalName:        conv.PtrToPGTextEmpty(descriptor.originalName),
		OriginalSummary:     conv.PtrToPGTextEmpty(descriptor.originalSummary),
		OriginalDescription: conv.PtrToPGTextEmpty(descriptor.originalDescription),
		XGram:               pgtype.Bool{Bool: descriptor.xGramFound, Valid: true},
		SchemaVersion:       "1.0.0",
		Schema:              schemaBytes,
		ServerEnvVar:        serverEnvVar,
		DefaultServerUrl:    conv.PtrToPGText(defaultServer),
		HeaderSettings:      headerSettings,
		QuerySettings:       querySettings,
		PathSettings:        pathSettings,
		RequestContentType:  conv.PtrToPGText(requestContentType),
		ResponseFilter:      responseFilter,
		ReadOnlyHint:        pgtype.Bool{Bool: inferReadOnlyHint(method), Valid: true},
		DestructiveHint:     pgtype.Bool{Bool: inferDestructiveHint(method), Valid: true},
		IdempotentHint:      pgtype.Bool{Bool: inferIdempotentHint(method), Valid: true},
		OpenWorldHint:       pgtype.Bool{Bool: true, Valid: true},
	}, deploymentEvents, nil
}

type Defs = *sequencedmap.Map[string, *oas3.JSONSchema[oas3.Referenceable]]

type capturedRequestBodySpeakeasy struct {
	valid       bool
	schema      *oas3.JSONSchema[oas3.Referenceable]
	required    bool
	contentType string
	defs        Defs
}

func captureRequestBodySpeakeasy(ctx context.Context, doc *openapi.OpenAPI, schemaCache *concurrentSchemaCache, opBudget *schemaBudget, docBudget *schemaBudget, requestBody *openapi.RequestBody) (capturedRequestBodySpeakeasy, error) {
	empty := capturedRequestBodySpeakeasy{} //nolint:exhaustruct_v5 // empty struct

	if requestBody == nil || requestBody.GetContent().Len() == 0 {
		return empty, nil
	}

	required := requestBody.GetRequired()

	contentType := ""
	var spec *openapi.MediaType

	for mt, mtspec := range requestBody.GetContent().All() {
		if slices.ContainsFunc(preferredRequestTypes, func(t *regexp.Regexp) bool {
			return t.MatchString(mt)
		}) {
			contentType = mt
			spec = mtspec
			break
		}
	}

	if contentType == "" {
		types := slices.Collect(requestBody.GetContent().Keys())
		return empty, tagError("unsupported-request", "no supported request body content type found: %s", strings.Join(types, ", "))
	}

	if spec == nil {
		return capturedRequestBodySpeakeasy{
			valid:       true,
			schema:      oas3.NewJSONSchemaFromSchema[oas3.Referenceable](&oas3.Schema{Type: oas3.NewTypeFromString("object"), AdditionalProperties: oas3.NewJSONSchemaFromBool(true)}),
			required:    required,
			contentType: contentType,
			defs:        nil,
		}, nil
	}

	schema, defs, err := extractJSONSchemaSpeakeasy(ctx, doc, schemaCache, opBudget, docBudget, "requestBody", spec.Schema)
	if err != nil {
		return empty, fmt.Errorf("failed to extract json schema: %w", err)
	}

	return capturedRequestBodySpeakeasy{
		valid:       true,
		schema:      schema,
		required:    required,
		contentType: contentType,
		defs:        defs,
	}, nil
}

func generateSchemaKey(js *oas3.JSONSchema[oas3.Referenceable]) string {
	return hashing.Hash(js)
}

func extractJSONSchemaSpeakeasy(ctx context.Context, doc *openapi.OpenAPI, schemaCache *concurrentSchemaCache, opBudget *schemaBudget, docBudget *schemaBudget, name string, js *oas3.JSONSchema[oas3.Referenceable]) (*oas3.JSONSchema[oas3.Referenceable], Defs, error) {
	if js == nil {
		return nil, nil, nil // TODO should this be an error?
	}

	line, col := js.GetRootNodeLine(), js.GetRootNodeColumn()

	cacheKey := generateSchemaKey(js)
	cached, exists, err := schemaCache.get(ctx, cacheKey, opBudget, docBudget)
	if err != nil {
		if errors.Is(err, ErrDocumentLimitExceeded) {
			return nil, nil, fmt.Errorf("%s (%d:%d): %w", name, line, col, err)
		}
		return nil, nil, tagError("cache-error", "%s (%d:%d): error loading cached schema: %w", name, line, col, err)
	}

	var schema *oas3.JSONSchema[oas3.Referenceable]
	if exists {
		schema = cached
	} else {
		// Serialize resolution, inlining, and cache marshaling against the
		// shared OpenAPI document because the parser's schema registry is
		// populated lazily without internal locking. withDocLock releases
		// docMu via defer even if a panic unwinds.
		var inlineErr error
		schemaCache.withDocLock(func() {
			if schemaCache.has(cacheKey) {
				return
			}
			if err := checkSchemaDepth(ctx, doc, js, MaxSchemaDepth, maxSchemaDepthCheckVisits); err != nil {
				inlineErr = fmt.Errorf("%s (%d:%d): %w", name, line, col, err)
				return
			}

			// Not in cache, perform inlining with explicit cycle budget.
			inlined, err := oas3.Inline(ctx, js, oas3.InlineOptions{
				ResolveOptions: oas3.ResolveOptions{
					TargetLocation:      "/",
					RootDocument:        doc,
					DisableExternalRefs: true,
				},
				RemoveUnusedDefs: true,
				MaxCycles:        MaxInlineCycles,
			})
			if err != nil {
				if errors.Is(err, oas3.ErrInlineTimeout) {
					if ctx.Err() != nil {
						inlineErr = fmt.Errorf("%s (%d:%d): %w", name, line, col, ctx.Err())
						return
					}
					inlineErr = fmt.Errorf("%s (%d:%d): %w: schema inlining exceeded the limit of %d cycles", name, line, col, ErrDocumentLimitExceeded, MaxInlineCycles)
					return
				}
				inlineErr = tagError("inline-error", "%s (%d:%d): error inlining schema: %w", name, line, col, err)
				return
			}

			// Marshal into the cache while holding docMu because oas3.Inline
			// shallow-copies sub-schemas that share core models with doc.
			if err := schemaCache.set(ctx, cacheKey, inlined); err != nil {
				if errors.Is(err, ErrDocumentLimitExceeded) {
					inlineErr = fmt.Errorf("%s (%d:%d): %w", name, line, col, err)
					return
				}
				inlineErr = tagError("cache-error", "%s (%d:%d): error caching schema: %w", name, line, col, err)
				return
			}
		})
		if inlineErr != nil {
			return nil, nil, inlineErr
		}

		// Return a freshly unmarshaled copy charged against both operation and
		// document materialization budgets so downstream marshaling cannot race
		// with other workers touching doc's shared core models.
		fresh, ok, err := schemaCache.get(ctx, cacheKey, opBudget, docBudget)
		if err != nil {
			if errors.Is(err, ErrDocumentLimitExceeded) {
				return nil, nil, fmt.Errorf("%s (%d:%d): %w", name, line, col, err)
			}
			return nil, nil, tagError("cache-error", "%s (%d:%d): error loading cached schema: %w", name, line, col, err)
		}
		if !ok {
			return nil, nil, tagError("cache-error", "%s (%d:%d): cached schema missing after write", name, line, col)
		}
		schema = fresh
	}

	// Extract definitions from the schema so they can be bubbled up to the
	// top-level schema. `schema` is a fresh copy owned by this caller, so
	// mutating it is safe.
	var defs *sequencedmap.Map[string, *oas3.JSONSchema[oas3.Referenceable]]
	if schema.IsLeft() {
		defs = schema.GetLeft().Defs
		schema.GetLeft().Defs = nil
	}

	return schema, defs, nil
}

func captureParametersSpeakeasy(ctx context.Context, logger *slog.Logger, doc *openapi.OpenAPI, schemaCache *concurrentSchemaCache, opBudget *schemaBudget, docBudget *schemaBudget, outputBudget *schemaBudget, params []*openapi.Parameter) (*oas3.JSONSchema[oas3.Referenceable], []byte, Defs, error) {
	if len(params) == 0 {
		return nil, nil, nil, nil
	}

	obj := createEmptyObjectSchema()

	entries := make([]paramSettingsEntry, 0, len(params))

	defs := sequencedmap.New[string, *oas3.JSONSchema[oas3.Referenceable]]()

	for _, param := range params {
		var paramSchema *oas3.JSONSchema[oas3.Referenceable]

		if param.Schema == nil {
			paramSchema = oas3.NewJSONSchemaFromSchema[oas3.Referenceable](&oas3.Schema{
				Type: oas3.NewTypeFromString("string"),
			})
		} else {
			var err error
			schemaCache.withDocLock(func() {
				_, err = param.Schema.Resolve(ctx, oas3.ResolveOptions{
					TargetLocation:      "/",
					RootDocument:        doc,
					DisableExternalRefs: true,
					SkipValidation:      true,
				})
				if err == nil {
					s := param.Schema.GetResolvedSchema()
					if s.IsLeft() && s.GetLeft().GetDescription() == "" && param.GetDescription() != "" {
						s.GetLeft().Description = new(param.GetDescription())
					}
				}
			})
			if err != nil {
				return nil, nil, nil, fmt.Errorf("error resolving parameter schema: %w", err)
			}

			es, d, err := extractJSONSchemaSpeakeasy(ctx, doc, schemaCache, opBudget, docBudget, param.Name, param.Schema)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("failed to extract json schema: %w", err)
			}

			paramSchema = es
			mergeDefs(ctx, logger, defs, d)
		}

		required := param.Required
		if param.GetIn() == openapi.ParameterInPath {
			required = new(true)
		}

		proxy := &OpenapiV3ParameterProxy{
			// We don't need the schema when plucking out the serialzating settings
			// for a parameter. It would only bloat the database so we're stripping
			// it out before storing.
			Schema:          nil,
			In:              param.GetIn().String(),
			Name:            param.GetName(),
			Description:     param.GetDescription(),
			Required:        required,
			Deprecated:      param.GetDeprecated(),
			AllowEmptyValue: param.GetAllowEmptyValue(),
			Style:           pointer.Value(param.Style).String(),
			Explode:         param.Explode,
		}

		obj.Properties.Set(param.Name, paramSchema)
		if pointer.Value(required) {
			obj.Required = append(obj.Required, param.Name)
		}

		entries = append(entries, paramSettingsEntry{name: param.Name, proxy: proxy})
	}

	spec, err := encodeParameterSettingsBounded(entries, opBudget, outputBudget)
	if err != nil {
		return nil, nil, nil, err
	}

	return oas3.NewJSONSchemaFromSchema[oas3.Referenceable](obj), spec, defs, nil
}

func addParametersToSchema(schema *oas3.Schema, params *sequencedmap.Map[string, *oas3.JSONSchema[oas3.Referenceable]]) {
	for key, val := range params.All() {
		if val == nil {
			continue
		}
		schema.Properties.Set(key, val)
		if val.GetResolvedSchema().IsLeft() && len(val.GetResolvedSchema().GetLeft().GetRequired()) > 0 {
			schema.Required = append(schema.Required, key)
		}
	}
}

func mergeDefs(ctx context.Context, logger *slog.Logger, a, b Defs) Defs {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}

	for key, val := range b.All() {
		if a.Has(key) {
			aHash := hashing.Hash(a.GetOrZero(key))
			bHash := hashing.Hash(val)
			if aHash != bHash {
				_ = oops.E(oops.CodeUnexpected, oops.Permanent(fmt.Errorf("hash mismatch for defs schema %s", key)), "hash mismatch for defs schema %s", key).LogError(ctx, logger)
				continue
			}
		} else {
			a.Set(key, val)
		}
	}

	return a
}

// inferReadOnlyHint returns true for read-only HTTP methods (GET, HEAD, OPTIONS).
func inferReadOnlyHint(method string) bool {
	switch strings.ToUpper(method) {
	case "GET", "HEAD", "OPTIONS":
		return true
	default:
		return false
	}
}

// inferDestructiveHint returns true for destructive HTTP methods (DELETE).
func inferDestructiveHint(method string) bool {
	return strings.EqualFold(method, "DELETE")
}

// inferIdempotentHint returns true for idempotent HTTP methods (GET, HEAD, OPTIONS, PUT, DELETE).
func inferIdempotentHint(method string) bool {
	switch strings.ToUpper(method) {
	case "GET", "HEAD", "OPTIONS", "PUT", "DELETE":
		return true
	default:
		return false
	}
}

func createEmptyObjectSchema() *oas3.Schema {
	return &oas3.Schema{
		Type:                 oas3.NewTypeFromString("object"),
		Properties:           sequencedmap.New[string, *oas3.JSONSchema[oas3.Referenceable]](),
		AdditionalProperties: oas3.NewJSONSchemaFromBool(false),
	}
}
