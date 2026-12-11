package otel

import (
	"context"
	"errors"
	"fmt"
	"io"

	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	collectormetricsv1 "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	metricsv1 "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"

	hooksgen "github.com/speakeasy-api/gram/server/gen/hooks"
	gen "github.com/speakeasy-api/gram/server/gen/otel"
)

// MaxOTLPMetricsPerExport bounds the number of metrics accepted in a single
// OTLP metrics export.
const MaxOTLPMetricsPerExport = 10_000

func (s *Service) Metrics(ctx context.Context, payload *gen.MetricsPayload, body io.ReadCloser) error {
	var export *collectormetricsv1.ExportMetricsServiceRequest
	var prevalidatedHooksPayload *hooksgen.MetricsPayload
	err := ingestOTLPExport(ctx, s.logger, otlpIngestSpec[*otelv1.InboundMetric]{
		signal:          "metric",
		contentEncoding: payload.ContentEncoding,
		body:            body,
		decode: func(ctx context.Context, raw []byte, tenant otlpIngestTenant) ([]*otelv1.InboundMetric, error) {
			provenance := (&otelv1.InboundMetric_Provenance_builder{
				Source:         new(ProvenanceSource),
				OrganizationId: &tenant.organizationID,
				ProjectId:      &tenant.projectID,
			}).Build()
			request, err := unmarshalOTLPMetricExport(ctx, raw)
			if err != nil {
				return nil, err
			}
			metrics, err := inboundMetricsFromExport(ctx, request, provenance)
			if err != nil {
				return nil, err
			}
			if validator, ok := s.hooksSink.(hooksMetricsValidator); ok {
				hooksPayload, convErr := hooksMetricsPayload(request)
				if convErr == nil {
					if valErr := validator.ValidateOTLPMetrics(ctx, hooksPayload); valErr != nil {
						return nil, fmt.Errorf("validate hooks OTLP metrics: %w", valErr)
					}
					prevalidatedHooksPayload = hooksPayload
				}
			}
			export = request
			return metrics, nil
		},
		validate:  validateInboundMetric,
		publisher: s.metricPublisher,
	})
	if err != nil {
		return err
	}
	// See Logs: forward only once the metric topic publish is durable.
	if prevalidatedHooksPayload != nil {
		s.hooksSink.IngestOTLPMetrics(ctx, prevalidatedHooksPayload)
		return nil
	}
	s.forwardMetricsToHooks(ctx, export)
	return nil
}

func unmarshalOTLPMetricExport(ctx context.Context, raw []byte) (*collectormetricsv1.ExportMetricsServiceRequest, error) {
	if err := preflightOTLPProtobuf(ctx, raw, MaxOTLPMetricsPerExport, "metric", "metrics", true); err != nil {
		return nil, err
	}
	request := &collectormetricsv1.ExportMetricsServiceRequest{ResourceMetrics: nil}
	if err := proto.Unmarshal(raw, request); err != nil {
		return nil, fmt.Errorf("decode OTLP metric export: %w", err)
	}
	return request, nil
}

func decodeOTLPMetricExport(ctx context.Context, raw []byte, provenance *otelv1.InboundMetric_Provenance) ([]*otelv1.InboundMetric, error) {
	request, err := unmarshalOTLPMetricExport(ctx, raw)
	if err != nil {
		return nil, err
	}
	return inboundMetricsFromExport(ctx, request, provenance)
}

func metricDataPointCount(metric *metricsv1.Metric) int {
	switch {
	case metric.GetGauge() != nil:
		return len(metric.GetGauge().GetDataPoints())
	case metric.GetSum() != nil:
		return len(metric.GetSum().GetDataPoints())
	case metric.GetHistogram() != nil:
		return len(metric.GetHistogram().GetDataPoints())
	case metric.GetExponentialHistogram() != nil:
		return len(metric.GetExponentialHistogram().GetDataPoints())
	case metric.GetSummary() != nil:
		return len(metric.GetSummary().GetDataPoints())
	default:
		return 0
	}
}

func inboundMetricsFromExport(ctx context.Context, request *collectormetricsv1.ExportMetricsServiceRequest, provenance *otelv1.InboundMetric_Provenance) ([]*otelv1.InboundMetric, error) {
	if len(request.GetResourceMetrics()) > MaxOTLPMetricsPerExport {
		return nil, fmt.Errorf("metric export exceeds maximum count of %d resource groups", MaxOTLPMetricsPerExport)
	}

	metrics := make([]*otelv1.InboundMetric, 0)
	normalizedSize := 0
	scopeGroups := 0
	dataPoints := 0
	for _, resourceMetrics := range request.GetResourceMetrics() {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("convert OTLP metric export: %w", err)
		}
		if resourceMetrics == nil {
			continue
		}

		var resource *otelv1.InboundMetric_Resource
		if source := resourceMetrics.GetResource(); source != nil {
			resource = new(otelv1.InboundMetric_Resource)
			if err := transcodeOTLPMessage(source, resource); err != nil {
				return nil, fmt.Errorf("convert OTLP metric resource: %w", err)
			}
		}

		for _, scopeMetrics := range resourceMetrics.GetScopeMetrics() {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("convert OTLP metric export: %w", err)
			}
			scopeGroups++
			if scopeGroups > MaxOTLPMetricsPerExport {
				return nil, fmt.Errorf("metric export exceeds maximum count of %d scope groups", MaxOTLPMetricsPerExport)
			}
			if scopeMetrics == nil {
				continue
			}

			var scope *otelv1.InboundMetric_InstrumentationScope
			if source := scopeMetrics.GetScope(); source != nil {
				scope = new(otelv1.InboundMetric_InstrumentationScope)
				if err := transcodeOTLPMessage(source, scope); err != nil {
					return nil, fmt.Errorf("convert OTLP metric instrumentation scope: %w", err)
				}
			}

			for _, metric := range scopeMetrics.GetMetrics() {
				if err := ctx.Err(); err != nil {
					return nil, fmt.Errorf("convert OTLP metric export: %w", err)
				}
				if metric == nil {
					continue
				}
				if len(metrics) >= MaxOTLPMetricsPerExport {
					return nil, fmt.Errorf("metric export exceeds maximum count of %d metrics", MaxOTLPMetricsPerExport)
				}
				points := metricDataPointCount(metric)
				if points > MaxOTLPMetricsPerExport-dataPoints {
					return nil, fmt.Errorf("metric export exceeds maximum count of %d data points", MaxOTLPMetricsPerExport)
				}
				dataPoints += points

				converted := new(otelv1.InboundMetric)
				if err := transcodeOTLPMessage(metric, converted); err != nil {
					return nil, fmt.Errorf("convert OTLP metric: %w", err)
				}

				converted.ClearResource()
				converted.ClearResourceSchemaUrl()
				converted.ClearScope()
				converted.ClearScopeSchemaUrl()
				converted.ClearProvenance()

				converted.SetResource(resource)
				converted.SetScope(scope)
				converted.SetProvenance(provenance)
				if schemaURL := resourceMetrics.GetSchemaUrl(); schemaURL != "" {
					converted.SetResourceSchemaUrl(schemaURL)
				}
				if schemaURL := scopeMetrics.GetSchemaUrl(); schemaURL != "" {
					converted.SetScopeSchemaUrl(schemaURL)
				}

				metricSize := proto.Size(converted)
				if metricSize > maxOTLPMetricBytes {
					return nil, fmt.Errorf("metric exceeds maximum size of %d bytes: got %d bytes", maxOTLPMetricBytes, metricSize)
				}
				if metricSize > MaxOTLPExportBytes-normalizedSize {
					return nil, fmt.Errorf("normalized metric export exceeds maximum size of %d bytes", MaxOTLPExportBytes)
				}
				normalizedSize += metricSize
				metrics = append(metrics, converted)
			}
		}
	}

	return metrics, nil
}

func validateInboundMetric(metric *otelv1.InboundMetric) error {
	if metric == nil {
		return errors.New("metric is required")
	}
	if metric.GetName() == "" {
		return errors.New("metric name is required")
	}
	if metric.WhichData() == otelv1.InboundMetric_Data_not_set_case {
		return errors.New("metric data is required")
	}
	if size := proto.Size(metric); size > maxOTLPMetricBytes {
		return fmt.Errorf("metric exceeds maximum size of %d bytes: got %d bytes", maxOTLPMetricBytes, size)
	}

	return nil
}
