package otel

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	otelv1 "github.com/speakeasy-api/gram/infra/gen/gram/otel/v1"
	collectorlogsv1 "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/protobuf/proto"

	gen "github.com/speakeasy-api/gram/server/gen/otel"
)

// MaxOTLPLogRecordsPerExport bounds the number of log records accepted in a
// single OTLP logs export. Standard OTel SDK batch defaults (512-2048) and
// Speakeasy's hooks relay stay well below this ceiling.
const MaxOTLPLogRecordsPerExport = 10_000

func (s *Service) Logs(ctx context.Context, payload *gen.LogsPayload, body io.ReadCloser) error {
	var export *collectorlogsv1.ExportLogsServiceRequest
	err := ingestOTLPExport(ctx, s.logger, otlpIngestSpec[*otelv1.InboundLogRecord]{
		signal:          "log",
		contentEncoding: payload.ContentEncoding,
		body:            body,
		decode: func(ctx context.Context, raw []byte, tenant otlpIngestTenant) ([]*otelv1.InboundLogRecord, error) {
			provenance := (&otelv1.InboundLogRecord_Provenance_builder{
				Source:         new(ProvenanceSource),
				OrganizationId: &tenant.organizationID,
				ProjectId:      &tenant.projectID,
			}).Build()
			request, err := unmarshalOTLPLogExport(ctx, raw)
			if err != nil {
				return nil, err
			}
			export = request
			return inboundLogRecordsFromExport(ctx, request, provenance)
		},
		validate:  ValidateInboundLogRecord,
		publisher: s.logPublisher,
	})
	if err != nil {
		return err
	}
	// Only after the log topic publish is durable: an exporter retry after a
	// failed publish must not write the hooks telemetry rows twice.
	s.forwardLogsToHooks(ctx, export)
	return nil
}

func unmarshalOTLPLogExport(ctx context.Context, raw []byte) (*collectorlogsv1.ExportLogsServiceRequest, error) {
	if err := preflightOTLPProtobuf(ctx, raw, MaxOTLPLogRecordsPerExport, "log", "log records", false); err != nil {
		return nil, err
	}
	request := &collectorlogsv1.ExportLogsServiceRequest{ResourceLogs: nil}
	if err := proto.Unmarshal(raw, request); err != nil {
		return nil, fmt.Errorf("decode OTLP log export: %w", err)
	}
	return request, nil
}

func inboundLogRecordsFromExport(ctx context.Context, request *collectorlogsv1.ExportLogsServiceRequest, provenance *otelv1.InboundLogRecord_Provenance) ([]*otelv1.InboundLogRecord, error) {
	if len(request.GetResourceLogs()) > MaxOTLPLogRecordsPerExport {
		return nil, fmt.Errorf("log export exceeds maximum count of %d resource groups", MaxOTLPLogRecordsPerExport)
	}

	records := make([]*otelv1.InboundLogRecord, 0)
	normalizedSize := 0
	scopeGroups := 0
	for _, resourceLogs := range request.GetResourceLogs() {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("convert OTLP log export: %w", err)
		}
		if resourceLogs == nil {
			continue
		}

		var resource *otelv1.InboundLogRecord_Resource
		if source := resourceLogs.GetResource(); source != nil {
			resource = &otelv1.InboundLogRecord_Resource{}
			if err := transcodeOTLPMessage(source, resource); err != nil {
				return nil, fmt.Errorf("convert OTLP resource: %w", err)
			}
		}

		for _, scopeLogs := range resourceLogs.GetScopeLogs() {
			if err := ctx.Err(); err != nil {
				return nil, fmt.Errorf("convert OTLP log export: %w", err)
			}
			scopeGroups++
			if scopeGroups > MaxOTLPLogRecordsPerExport {
				return nil, fmt.Errorf("log export exceeds maximum count of %d scope groups", MaxOTLPLogRecordsPerExport)
			}
			if scopeLogs == nil {
				continue
			}

			var scope *otelv1.InboundLogRecord_InstrumentationScope
			if source := scopeLogs.GetScope(); source != nil {
				scope = &otelv1.InboundLogRecord_InstrumentationScope{}
				if err := transcodeOTLPMessage(source, scope); err != nil {
					return nil, fmt.Errorf("convert OTLP instrumentation scope: %w", err)
				}
			}

			for _, record := range scopeLogs.GetLogRecords() {
				if err := ctx.Err(); err != nil {
					return nil, fmt.Errorf("convert OTLP log export: %w", err)
				}
				if record == nil {
					continue
				}
				if len(records) >= MaxOTLPLogRecordsPerExport {
					return nil, fmt.Errorf("log export exceeds maximum count of %d log records", MaxOTLPLogRecordsPerExport)
				}

				converted := &otelv1.InboundLogRecord{}
				if err := transcodeOTLPMessage(record, converted); err != nil {
					return nil, fmt.Errorf("convert OTLP log record: %w", err)
				}

				converted.ClearRecordId()
				converted.ClearResource()
				converted.ClearResourceSchemaUrl()
				converted.ClearScope()
				converted.ClearScopeSchemaUrl()
				converted.ClearProvenance()

				converted.SetRecordId(uuid.NewString())
				// OTLP receivers stamp observed time when the producer did
				// not. Stamping before the first publish keeps the value
				// stable across Pub/Sub redeliveries, which downstream
				// ClickHouse writers rely on for a deterministic dedup key.
				if converted.GetObservedTimeUnixNano() == 0 {
					converted.SetObservedTimeUnixNano(uint64(time.Now().UnixNano()))
				}
				converted.SetResource(resource)
				converted.SetProvenance(provenance)
				converted.SetScope(scope)

				if schemaURL := resourceLogs.GetSchemaUrl(); schemaURL != "" {
					converted.SetResourceSchemaUrl(schemaURL)
				}
				if schemaURL := scopeLogs.GetSchemaUrl(); schemaURL != "" {
					converted.SetScopeSchemaUrl(schemaURL)
				}

				recordSize := proto.Size(converted)
				if recordSize > maxOTLPLogRecordBytes {
					return nil, fmt.Errorf("log record exceeds maximum size of %d bytes: got %d bytes", maxOTLPLogRecordBytes, recordSize)
				}
				if recordSize > MaxOTLPExportBytes-normalizedSize {
					return nil, fmt.Errorf("normalized log export exceeds maximum size of %d bytes", MaxOTLPExportBytes)
				}
				normalizedSize += recordSize
				records = append(records, converted)
			}
		}
	}

	return records, nil
}

// ValidateInboundLogRecord enforces the ingest-edge contract on a log record
// before it is published to the inbound pipeline topic: a record id must be
// assigned, the record must fit the relay export budget, and trace/span ids
// must be empty or exactly OTLP-sized. Exported so the hooks OTLP tee can
// apply the same contract when it republishes records into this pipeline.
func ValidateInboundLogRecord(record *otelv1.InboundLogRecord) error {
	if record == nil {
		return errors.New("log record is required")
	}
	if record.GetRecordId() == "" {
		return errors.New("log record ID is required")
	}
	if size := proto.Size(record); size > maxOTLPLogRecordBytes {
		return fmt.Errorf("log record exceeds maximum size of %d bytes: got %d bytes", maxOTLPLogRecordBytes, size)
	}
	if size := len(record.GetTraceId()); size != 0 && size != otlpTraceIDSize {
		return fmt.Errorf("trace ID must be empty or %d bytes, got %d", otlpTraceIDSize, size)
	}
	if size := len(record.GetSpanId()); size != 0 && size != otlpSpanIDSize {
		return fmt.Errorf("span ID must be empty or %d bytes, got %d", otlpSpanIDSize, size)
	}

	return nil
}
