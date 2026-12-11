// Package riskfindingattribution repairs ClickHouse risk_findings rows whose
// chat attribution was never stamped. The findings writer resolves a
// message-anchored finding's chat, user, assistant, surface and team from
// Postgres at ingest; when that read missed (for example a lagging read
// replica that had not yet seen the message) the row landed with every
// attribution column empty. Export finds those rows and resolves their
// attribution with the writer's own query into a CSV an operator can review,
// and Backfill applies the reviewed CSV to ClickHouse.
package riskfindingattribution

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Status says whether Export resolved a finding's attribution, and why not
// when it did not.
type Status string

const (
	// StatusResolved marks a finding whose attribution was resolved. Only
	// these rows are applied by Backfill.
	StatusResolved Status = "resolved"

	// StatusNotFoundInProject marks a finding whose chat message does not
	// resolve in the finding's own project: the message is gone, or it or its
	// chat belongs to another project. The writer leaves such a finding
	// unattributed too, rather than stamp another project's user.
	StatusNotFoundInProject Status = "not_found_in_project"

	// StatusInvalidAnchor marks a finding whose chat_message_id or project_id
	// is not a UUID, so no lookup was possible.
	StatusInvalidAnchor Status = "invalid_anchor"

	// StatusUnencodableValue marks a finding whose resolved attribution holds
	// a carriage return. CSV readers rewrite a CRLF inside a quoted field to
	// LF, so the value could not survive the file unchanged and is not
	// exported.
	StatusUnencodableValue Status = "unencodable_value"
)

// Record is one CSV row: the keys that identify a finding's risk_findings
// rows and the attribution to stamp on them. Attribution fields are empty
// unless Status is StatusResolved.
type Record struct {
	// ID is the finding id shared by every copy of the finding.
	ID uuid.UUID

	// OrganizationID is the finding's organization_id, used to bound writes
	// to the finding's tenant.
	OrganizationID string

	// ProjectID is the finding's project_id.
	ProjectID string

	// ChatMessageID is the message the finding was detected in.
	ChatMessageID string

	// FirstCreatedAt is the earliest created_at over every copy of the
	// finding. A rescan publishes the same finding id with a new scan time,
	// so copies can differ.
	FirstCreatedAt time.Time

	// LastCreatedAt is the latest created_at over every copy of the finding.
	// With FirstCreatedAt it bounds writes to the partitions holding the
	// finding's copies.
	LastCreatedAt time.Time

	// Status says whether attribution was resolved.
	Status Status

	// ChatID is the resolved chats.id.
	ChatID string

	// UserID is the resolved internal user id.
	UserID string

	// ExternalUserID is the resolved external user id.
	ExternalUserID string

	// AssistantID is the chat's live assistant link, empty when none.
	AssistantID string

	// ChatSource is the canonical product surface of the message.
	ChatSource string

	// Team is the resolved user's directory department.
	Team string

	// UserEmail is the resolved internal user's email.
	UserEmail string

	// MessageCreatedAt is the scanned message's event time. When it is
	// unknown it is the unattributed copy's scan time, matching what the
	// writer stamps.
	MessageCreatedAt time.Time
}

// header is the CSV column order. Read rejects a file whose header differs,
// so a CSV from another tool or version is never applied.
var header = []string{
	"id",
	"organization_id",
	"project_id",
	"chat_message_id",
	"first_created_at",
	"last_created_at",
	"status",
	"chat_id",
	"user_id",
	"external_user_id",
	"assistant_id",
	"chat_source",
	"team",
	"user_email",
	"message_created_at",
}

// Earliest and latest times ClickHouse statements can carry: the tool binds
// times as Unix nanoseconds in an Int64, which spans 1677-09-21 to
// 2262-04-11.
var (
	minUnixNanoTime = time.Unix(0, math.MinInt64).UTC()
	maxUnixNanoTime = time.Unix(0, math.MaxInt64).UTC()
)

// CheckUnixNanoRange fails when t cannot be bound as Unix nanoseconds.
// time.Time.UnixNano is undefined outside that range, so an unchecked time
// would silently bind as a different one.
func CheckUnixNanoRange(t time.Time) error {
	if t.Before(minUnixNanoTime) || t.After(maxUnixNanoTime) {
		return fmt.Errorf("%s is outside %s to %s", t.Format(time.RFC3339Nano), minUnixNanoTime.Format(time.RFC3339), maxUnixNanoTime.Format(time.RFC3339))
	}
	return nil
}

// Writer writes Records as CSV.
type Writer struct {
	w *csv.Writer
}

// NewWriter writes the header and returns a Writer over out.
func NewWriter(out io.Writer) (*Writer, error) {
	w := csv.NewWriter(out)
	if err := w.Write(header); err != nil {
		return nil, fmt.Errorf("write csv header: %w", err)
	}
	return &Writer{w: w}, nil
}

// Write appends one record. It refuses a field holding a carriage return,
// which a CSV reader would not read back unchanged.
func (w *Writer) Write(r Record) error {
	fields := []string{
		r.ID.String(),
		r.OrganizationID,
		r.ProjectID,
		r.ChatMessageID,
		r.FirstCreatedAt.UTC().Format(time.RFC3339Nano),
		r.LastCreatedAt.UTC().Format(time.RFC3339Nano),
		string(r.Status),
		r.ChatID,
		r.UserID,
		r.ExternalUserID,
		r.AssistantID,
		r.ChatSource,
		r.Team,
		r.UserEmail,
		r.MessageCreatedAt.UTC().Format(time.RFC3339Nano),
	}
	for i, f := range fields {
		if strings.ContainsRune(f, '\r') {
			return fmt.Errorf("write csv record %s: %s holds a carriage return", r.ID, header[i])
		}
	}
	if err := w.w.Write(fields); err != nil {
		return fmt.Errorf("write csv record %s: %w", r.ID, err)
	}
	return nil
}

// Flush writes any buffered records to the underlying writer.
func (w *Writer) Flush() error {
	w.w.Flush()
	if err := w.w.Error(); err != nil {
		return fmt.Errorf("flush csv: %w", err)
	}
	return nil
}

// ReadAll parses a CSV written by Writer. It fails on the first malformed
// row, naming its line, so a hand-edited file is never partly applied.
func ReadAll(in io.Reader) ([]Record, error) {
	r := csv.NewReader(in)
	r.FieldsPerRecord = len(header)

	got, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("read csv header: %w", err)
	}
	if !slices.Equal(got, header) {
		return nil, fmt.Errorf("unexpected csv header %q, want %q", got, header)
	}

	var out []Record
	for {
		fields, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read csv: %w", err)
		}
		line, _ := r.FieldPos(0)
		rec, err := parseRecord(fields)
		if err != nil {
			return nil, fmt.Errorf("csv line %d: %w", line, err)
		}
		out = append(out, rec)
	}
}

func parseTime(column, value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse %s: %w", column, err)
	}
	if err := CheckUnixNanoRange(t); err != nil {
		return time.Time{}, fmt.Errorf("parse %s: %w", column, err)
	}
	return t.UTC(), nil
}

func parseRecord(f []string) (Record, error) {
	id, err := uuid.Parse(f[0])
	if err != nil {
		return Record{}, fmt.Errorf("parse id: %w", err)
	}
	firstCreatedAt, err := parseTime("first_created_at", f[4])
	if err != nil {
		return Record{}, err
	}
	lastCreatedAt, err := parseTime("last_created_at", f[5])
	if err != nil {
		return Record{}, err
	}
	if lastCreatedAt.Before(firstCreatedAt) {
		return Record{}, errors.New("last_created_at is before first_created_at")
	}
	messageCreatedAt, err := parseTime("message_created_at", f[14])
	if err != nil {
		return Record{}, err
	}

	rec := Record{
		ID:               id,
		OrganizationID:   f[1],
		ProjectID:        f[2],
		ChatMessageID:    f[3],
		FirstCreatedAt:   firstCreatedAt,
		LastCreatedAt:    lastCreatedAt,
		Status:           Status(f[6]),
		ChatID:           f[7],
		UserID:           f[8],
		ExternalUserID:   f[9],
		AssistantID:      f[10],
		ChatSource:       f[11],
		Team:             f[12],
		UserEmail:        f[13],
		MessageCreatedAt: messageCreatedAt,
	}

	switch rec.Status {
	case StatusResolved:
		// A resolved row must carry the chat it was resolved to: Backfill
		// selects its targets by an empty chat_id, so stamping an empty one
		// would leave the row a target forever.
		if _, err := uuid.Parse(rec.ChatID); err != nil {
			return Record{}, fmt.Errorf("resolved row has invalid chat_id: %w", err)
		}
		if rec.OrganizationID == "" || rec.ChatMessageID == "" {
			return Record{}, errors.New("resolved row is missing organization_id or chat_message_id")
		}
	case StatusNotFoundInProject, StatusInvalidAnchor, StatusUnencodableValue:
	default:
		return Record{}, fmt.Errorf("unknown status %q", rec.Status)
	}
	return rec, nil
}
