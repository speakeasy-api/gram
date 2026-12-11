package otel

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/speakeasy-api/gram/infra/pkg/gcp"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/o11y"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

const (
	// OTLP protobuf field numbers shared by ExportLogsServiceRequest,
	// ExportTraceServiceRequest, and ExportMetricsServiceRequest.
	otlpWireFieldResourceGroups protowire.Number = 1
	otlpWireFieldScopeGroups    protowire.Number = 2
	otlpWireFieldItems          protowire.Number = 2

	// OTLP Metric data oneof field numbers and the shared data_points field
	// number inside Gauge, Sum, Histogram, ExponentialHistogram, and Summary.
	otlpWireFieldMetricGauge                protowire.Number = 5
	otlpWireFieldMetricSum                  protowire.Number = 7
	otlpWireFieldMetricHistogram            protowire.Number = 9
	otlpWireFieldMetricExponentialHistogram protowire.Number = 10
	otlpWireFieldMetricSummary              protowire.Number = 11
	otlpWireFieldMetricDataPoints           protowire.Number = 1
)

type otlpIngestTenant struct {
	organizationID string
	projectID      string
}

type otlpIngestSpec[M any] struct {
	signal          string
	contentEncoding *string
	body            io.ReadCloser
	decode          func(context.Context, []byte, otlpIngestTenant) ([]M, error)
	validate        func(M) error
	publisher       gcp.Publisher[M]
}

// ingestOTLPExport owns the transport and durability contract shared by OTLP
// signals. Signal-specific callers provide only tree decoding and item
// validation; this function authenticates tenancy, bounds decompression,
// validates the complete export before publishing any prefix, and settles every
// queued publish before acknowledging the exporter.
func ingestOTLPExport[M any](ctx context.Context, logger *slog.Logger, spec otlpIngestSpec[M]) (err error) {
	authCtx, ok := contextvalues.GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.ProjectID == nil {
		return oops.C(oops.CodeUnauthorized)
	}

	defer o11y.NoLogDefer(func() error { return spec.body.Close() })

	// Both the encoded body and, for a compressed one, what it expands to are
	// capped: the size of an export as sent says nothing about how much of it a
	// gzip stream unpacks into.
	wireLimit := &io.LimitedReader{R: spec.body, N: MaxOTLPExportBytes + 1}
	var reader io.Reader = wireLimit
	switch encoding := strings.ToLower(strings.TrimSpace(conv.PtrValOr(spec.contentEncoding, ""))); encoding {
	case "", "identity":
	case "gzip":
		decompressed, err := gzip.NewReader(reader)
		if err != nil {
			if wireLimit.N == 0 {
				return oops.E(oops.CodeRequestTooLarge, nil, "OTLP %s export exceeds %d MiB", spec.signal, MaxOTLPExportBytes/constants.MiB)
			}
			return oops.E(oops.CodeBadRequest, err, "unable to read gzipped OTLP %s export", spec.signal).LogWarn(ctx, logger)
		}
		defer o11y.NoLogDefer(func() error { return decompressed.Close() })

		reader = io.LimitReader(decompressed, MaxOTLPExportBytes+1)
	default:
		return oops.E(oops.CodeUnsupportedMedia, nil, "unsupported OTLP content encoding %q", encoding)
	}

	raw, err := io.ReadAll(reader)
	if err != nil {
		if wireLimit.N == 0 {
			return oops.E(oops.CodeRequestTooLarge, nil, "OTLP %s export exceeds %d MiB", spec.signal, MaxOTLPExportBytes/constants.MiB)
		}
		return oops.E(oops.CodeBadRequest, err, "unable to read OTLP %s export", spec.signal).LogWarn(ctx, logger)
	}
	if len(raw) > MaxOTLPExportBytes {
		return oops.E(oops.CodeRequestTooLarge, nil, "OTLP %s export exceeds %d MiB", spec.signal, MaxOTLPExportBytes/constants.MiB)
	}

	if err := ctx.Err(); err != nil {
		return oops.E(oops.CodeUnexpected, err, "unable to accept OTLP %s export", spec.signal).LogWarn(ctx, logger)
	}

	// Tenancy comes from the authenticated request, never from producer-controlled
	// resource attributes.
	tenant := otlpIngestTenant{
		organizationID: authCtx.ActiveOrganizationID,
		projectID:      authCtx.ProjectID.String(),
	}
	items, err := spec.decode(ctx, raw, tenant)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(err, ctxErr) {
			return oops.E(oops.CodeUnexpected, err, "unable to accept OTLP %s export", spec.signal).LogWarn(ctx, logger)
		}
		return oops.E(oops.CodeBadRequest, err, "invalid OTLP %s export", spec.signal).LogWarn(ctx, logger)
	}

	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return oops.E(oops.CodeUnexpected, err, "unable to accept OTLP %s export", spec.signal).LogWarn(ctx, logger)
		}
		if err := spec.validate(item); err != nil {
			return oops.E(oops.CodeBadRequest, err, "invalid OTLP %s export", spec.signal).LogWarn(ctx, logger)
		}
	}

	// Enqueue the complete export before settling results so the publisher can
	// flush it as one batch. Waiting for every result makes Pub/Sub durability a
	// precondition of acknowledging the OTLP exporter.
	results := make([]gcp.PublishResult, 0, len(items))
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return oops.E(oops.CodeUnexpected, err, "unable to accept OTLP %s export", spec.signal).LogWarn(ctx, logger)
		}
		results = append(results, spec.publisher.Publish(ctx, item))
	}

	var publishErr error
	for _, result := range results {
		if _, err := result.Get(ctx); err != nil {
			publishErr = errors.Join(publishErr, err)
		}
	}
	if publishErr != nil {
		return oops.E(oops.CodeUnexpected, publishErr, "unable to accept OTLP %s export", spec.signal).LogError(ctx, logger)
	}

	return nil
}

// preflightOTLPProtobuf walks an encoded OTLP export request using protowire
// without allocating message structs, rejecting exports whose resource groups,
// scope groups, items, or metric data points exceed maxCount before
// proto.Unmarshal materializes the tree.
func preflightOTLPProtobuf(
	ctx context.Context,
	raw []byte,
	maxCount int,
	signal string,
	itemLabel string,
	countMetricPoints bool,
) error {
	resourceGroups := 0
	scopeGroups := 0
	items := 0
	dataPoints := 0

	remaining := raw
	for len(remaining) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("preflight OTLP %s export: %w", signal, err)
		}
		fieldNum, wireType, tagLen := protowire.ConsumeTag(remaining)
		if tagLen < 0 {
			return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(tagLen))
		}
		remaining = remaining[tagLen:]

		if fieldNum == otlpWireFieldResourceGroups && wireType == protowire.BytesType {
			resourceGroups++
			if resourceGroups > maxCount {
				return fmt.Errorf("%s export exceeds maximum count of %d resource groups", signal, maxCount)
			}
			resourceBytes, valueLen := protowire.ConsumeBytes(remaining)
			if valueLen < 0 {
				return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(valueLen))
			}
			remaining = remaining[valueLen:]

			if err := preflightOTLPResourceGroup(ctx, resourceBytes, maxCount, signal, itemLabel, countMetricPoints, &scopeGroups, &items, &dataPoints); err != nil {
				return err
			}
			continue
		}

		valueLen := protowire.ConsumeFieldValue(fieldNum, wireType, remaining)
		if valueLen < 0 {
			return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(valueLen))
		}
		remaining = remaining[valueLen:]
	}

	return nil
}

func preflightOTLPResourceGroup(
	ctx context.Context,
	raw []byte,
	maxCount int,
	signal string,
	itemLabel string,
	countMetricPoints bool,
	scopeGroups *int,
	items *int,
	dataPoints *int,
) error {
	remaining := raw
	for len(remaining) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("preflight OTLP %s export: %w", signal, err)
		}
		fieldNum, wireType, tagLen := protowire.ConsumeTag(remaining)
		if tagLen < 0 {
			return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(tagLen))
		}
		remaining = remaining[tagLen:]

		if fieldNum == otlpWireFieldScopeGroups && wireType == protowire.BytesType {
			*scopeGroups++
			if *scopeGroups > maxCount {
				return fmt.Errorf("%s export exceeds maximum count of %d scope groups", signal, maxCount)
			}
			scopeBytes, valueLen := protowire.ConsumeBytes(remaining)
			if valueLen < 0 {
				return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(valueLen))
			}
			remaining = remaining[valueLen:]

			if err := preflightOTLPScopeGroup(ctx, scopeBytes, maxCount, signal, itemLabel, countMetricPoints, items, dataPoints); err != nil {
				return err
			}
			continue
		}

		valueLen := protowire.ConsumeFieldValue(fieldNum, wireType, remaining)
		if valueLen < 0 {
			return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(valueLen))
		}
		remaining = remaining[valueLen:]
	}

	return nil
}

func preflightOTLPScopeGroup(
	ctx context.Context,
	raw []byte,
	maxCount int,
	signal string,
	itemLabel string,
	countMetricPoints bool,
	items *int,
	dataPoints *int,
) error {
	remaining := raw
	for len(remaining) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("preflight OTLP %s export: %w", signal, err)
		}
		fieldNum, wireType, tagLen := protowire.ConsumeTag(remaining)
		if tagLen < 0 {
			return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(tagLen))
		}
		remaining = remaining[tagLen:]

		if fieldNum == otlpWireFieldItems && wireType == protowire.BytesType {
			*items++
			if *items > maxCount {
				return fmt.Errorf("%s export exceeds maximum count of %d %s", signal, maxCount, itemLabel)
			}
			itemBytes, valueLen := protowire.ConsumeBytes(remaining)
			if valueLen < 0 {
				return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(valueLen))
			}
			remaining = remaining[valueLen:]

			if countMetricPoints {
				if err := preflightOTLPMetricDataPoints(ctx, itemBytes, maxCount, dataPoints); err != nil {
					return err
				}
			}
			continue
		}

		valueLen := protowire.ConsumeFieldValue(fieldNum, wireType, remaining)
		if valueLen < 0 {
			return fmt.Errorf("decode OTLP %s export: %w", signal, protowire.ParseError(valueLen))
		}
		remaining = remaining[valueLen:]
	}

	return nil
}

func preflightOTLPMetricDataPoints(ctx context.Context, raw []byte, maxCount int, dataPoints *int) error {
	remaining := raw
	for len(remaining) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("preflight OTLP metric export: %w", err)
		}
		fieldNum, wireType, tagLen := protowire.ConsumeTag(remaining)
		if tagLen < 0 {
			return fmt.Errorf("decode OTLP metric export: %w", protowire.ParseError(tagLen))
		}
		remaining = remaining[tagLen:]

		isMetricData := wireType == protowire.BytesType &&
			(fieldNum == otlpWireFieldMetricGauge ||
				fieldNum == otlpWireFieldMetricSum ||
				fieldNum == otlpWireFieldMetricHistogram ||
				fieldNum == otlpWireFieldMetricExponentialHistogram ||
				fieldNum == otlpWireFieldMetricSummary)
		if isMetricData {
			dataBytes, valueLen := protowire.ConsumeBytes(remaining)
			if valueLen < 0 {
				return fmt.Errorf("decode OTLP metric export: %w", protowire.ParseError(valueLen))
			}
			remaining = remaining[valueLen:]

			if err := preflightOTLPDataPointList(ctx, dataBytes, maxCount, dataPoints); err != nil {
				return err
			}
			continue
		}

		valueLen := protowire.ConsumeFieldValue(fieldNum, wireType, remaining)
		if valueLen < 0 {
			return fmt.Errorf("decode OTLP metric export: %w", protowire.ParseError(valueLen))
		}
		remaining = remaining[valueLen:]
	}

	return nil
}

func preflightOTLPDataPointList(ctx context.Context, raw []byte, maxCount int, dataPoints *int) error {
	remaining := raw
	for len(remaining) > 0 {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("preflight OTLP metric export: %w", err)
		}
		fieldNum, wireType, tagLen := protowire.ConsumeTag(remaining)
		if tagLen < 0 {
			return fmt.Errorf("decode OTLP metric export: %w", protowire.ParseError(tagLen))
		}
		remaining = remaining[tagLen:]

		if fieldNum == otlpWireFieldMetricDataPoints && wireType == protowire.BytesType {
			*dataPoints++
			if *dataPoints > maxCount {
				return fmt.Errorf("metric export exceeds maximum count of %d data points", maxCount)
			}
		}

		valueLen := protowire.ConsumeFieldValue(fieldNum, wireType, remaining)
		if valueLen < 0 {
			return fmt.Errorf("decode OTLP metric export: %w", protowire.ParseError(valueLen))
		}
		remaining = remaining[valueLen:]
	}

	return nil
}
