package mcpregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
	"github.com/speakeasy-api/gram/server/internal/o11y"
)

var ErrConflict = errors.New("registry entry conflict")

var ErrInvalidToken = errors.New("invalid registry write token")

// ErrEndpointStructureImmutable enforces a temporary restriction for the initial
// catalog rollout: endpoint structure is frozen even
// when no references exist. Switching providers alone does not make edits safe.
// Relax this only when endpoint changes can safely preserve existing references.
var ErrEndpointStructureImmutable = errors.New("registry endpoint structure is immutable")

var tokenSyntax = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$`)

func Token(e Entry) string { return e.UpdatedAt.UTC().Format(time.RFC3339Nano) }

// ParseToken validates the opaque write precondition shared by service and adapters.
func ParseToken(token string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, token)
	if err != nil || !tokenSyntax.MatchString(token) {
		return time.Time{}, ErrInvalidToken
	}
	return parsed, nil
}

func (s *Service) Create(ctx context.Context, data json.RawMessage) (Entry, error) {
	return s.create(ctx, data, true)
}

// CreateUnpublished creates an entry that has never been published: it is
// hidden from discovery from its first commit and carries no publication
// timestamp until staff publish it.
func (s *Service) CreateUnpublished(ctx context.Context, data json.RawMessage) (Entry, error) {
	return s.create(ctx, data, false)
}

func (s *Service) create(ctx context.Context, data json.RawMessage, published bool) (Entry, error) {
	if err := s.CheckWritable(recordName(data)); err != nil {
		return Entry{}, err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Entry{}, fmt.Errorf("begin registry create: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	created, err := s.createTx(ctx, tx, data, published)
	if err != nil {
		return Entry{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Entry{}, fmt.Errorf("commit registry create: %w", err)
	}
	return created, nil
}

// CreateTx creates a published entry inside the caller's transaction, so the
// insert commits or rolls back with the caller's other writes.
func (s *Service) CreateTx(ctx context.Context, tx pgx.Tx, data json.RawMessage) (Entry, error) {
	if err := s.CheckWritable(recordName(data)); err != nil {
		return Entry{}, err
	}
	return s.createTx(ctx, tx, data, true)
}

// LockOverlayPublicationTx serializes promotion's endpoint check and write
// with catalogue sync. Take it before checking for endpoint duplicates.
func (s *Service) LockOverlayPublicationTx(ctx context.Context, tx pgx.Tx) error {
	if err := repo.New(tx).LockCatalogueSync(ctx); err != nil {
		return fmt.Errorf("lock catalogue publication: %w", err)
	}
	return nil
}

// CreateOverlayTx creates a published promotion overlay entry inside the
// caller's transaction. A later code entry replaces it (see SourceOverlay).
func (s *Service) CreateOverlayTx(ctx context.Context, tx pgx.Tx, data json.RawMessage) (Entry, error) {
	if err := s.CheckWritable(recordName(data)); err != nil {
		return Entry{}, err
	}
	return s.insertTx(ctx, tx, data, true, SourceOverlay)
}

func (s *Service) createTx(ctx context.Context, tx pgx.Tx, data json.RawMessage, published bool) (Entry, error) {
	return s.insertTx(ctx, tx, data, published, SourceDatabase)
}

// insertTx creates an entry. A SourceCode insert comes from Sync, which
// checks the final Okta claims of the whole batch itself, so it skips the
// check here.
func (s *Service) insertTx(ctx context.Context, tx pgx.Tx, data json.RawMessage, published bool, source string) (Entry, error) {
	// The column has no CHECK constraint, so the writer guards its values.
	if source != SourceCode && source != SourceDatabase && source != SourceOverlay {
		return Entry{}, fmt.Errorf("unknown registry entry source %q", source)
	}
	checkOkta := source != SourceCode
	if issues := s.validator.Validate(data); len(issues) > 0 {
		return Entry{}, &InvalidError{Issues: issues}
	}
	var publishedAt time.Time
	if published {
		publishedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	data, err := canonicalMetadata(data, time.Time{}, publishedAt)
	if err != nil {
		return Entry{}, err
	}
	q := repo.New(tx)
	data, err = s.canonicalIcons(ctx, q, data)
	if err != nil {
		return Entry{}, err
	}
	if checkOkta {
		if err := checkOktaMappingConflicts(ctx, q, uuid.Nil, data); err != nil {
			return Entry{}, err
		}
	}
	params := repo.CreateEntryParams{
		Data:      data,
		Published: published,
		PublishedAt: pgtype.Timestamptz{
			Time:             publishedAt,
			InfinityModifier: pgtype.Finite,
			Valid:            published,
		},
		Source:            source,
		StoredRecordLimit: StoredRecordByteLimit,
	}
	row, err := q.CreateEntry(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return Entry{}, storedSizeError()
	}
	var pgerr *pgconn.PgError
	if errors.As(err, &pgerr) && pgerr.Code == pgerrcode.UniqueViolation && pgerr.ConstraintName == "mcp_registry_entries_name_key" {
		return Entry{}, ErrConflict
	}
	return entry(row, err)
}

// GetByNameTx reads an entry by server name inside the caller's transaction.
func (s *Service) GetByNameTx(ctx context.Context, tx pgx.Tx, name string) (Entry, error) {
	return entry(repo.New(tx).GetEntryByName(ctx, name))
}

// NameTakenTx reports whether an entry already uses the record's server name.
func NameTakenTx(ctx context.Context, tx pgx.Tx, data json.RawMessage) (bool, error) {
	name := recordName(data)
	if name == "" {
		return false, nil
	}
	_, err := entry(repo.New(tx).GetEntryByName(ctx, name))
	switch {
	case errors.Is(err, ErrNotFound):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("look up registry entry name: %w", err)
	default:
		return true, nil
	}
}

func (s *Service) Save(ctx context.Context, id uuid.UUID, token string, data json.RawMessage) (Entry, error) {
	return s.mutate(ctx, id, token, data, nil)
}

func (s *Service) SetPublished(ctx context.Context, id uuid.UUID, token string, published bool) (Entry, error) {
	return s.mutate(ctx, id, token, nil, &published)
}

func (s *Service) mutate(ctx context.Context, id uuid.UUID, token string, data json.RawMessage, published *bool) (Entry, error) {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return Entry{}, fmt.Errorf("begin registry mutation: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return tx.Rollback(ctx) })
	result, err := s.mutateTx(ctx, tx, id, token, data, published, false)
	if err != nil {
		return Entry{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Entry{}, fmt.Errorf("commit registry mutation: %w", err)
	}
	return result, nil
}

// iconsOnly marks a catalog icon replacement, which code-owned entries still
// accept for the slots their repository icons don't own.
func (s *Service) mutateTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, token string, data json.RawMessage, published *bool, iconsOnly bool) (Entry, error) {
	if published != nil && *published {
		// Match sync's lock order: catalogue lock, row, then Okta claims.
		if err := s.LockOverlayPublicationTx(ctx, tx); err != nil {
			return Entry{}, err
		}
	}
	q := repo.New(tx)
	old, err := entry(q.LockEntry(ctx, id))
	if err != nil {
		return Entry{}, err
	}
	parsed, err := ParseToken(token)
	if err != nil {
		return Entry{}, err
	}
	if !parsed.Equal(old.UpdatedAt) {
		return Entry{}, ErrConflict
	}
	if published == nil {
		if err := s.checkCodeIcons(old, data); err != nil {
			return Entry{}, err
		}
	}
	if !iconsOnly {
		if err := s.CheckWritableEntry(old); err != nil {
			// The staff editor saves icon uploads and removals as a full
			// record, so a save that changes nothing but the catalog icons
			// counts as an icon replacement. Only code-owned saves pay for
			// the comparison.
			if published != nil || len(data) > StoredRecordByteLimit || !onlyCatalogIconsDiffer(old.Data, data) {
				return Entry{}, err
			}
			// Nothing changed: keep the edit token so a pending icon edit
			// does not go stale.
			if equalJSON(old.Data, data) {
				return old, nil
			}
		}
	}
	if published == nil {
		if issues := s.validator.Validate(data); len(issues) > 0 {
			return Entry{}, &InvalidError{Issues: issues}
		}
		data, err = s.canonicalIcons(ctx, q, data)
		if err != nil {
			return Entry{}, err
		}
		// Save replaces the full raw record, including unknown metadata. Its name
		// is required by the record schema and must preserve the stored identity.
		if recordName(old.Data) != recordName(data) {
			return Entry{}, &InvalidError{Issues: []Issue{{Path: "/server/name", Message: "name is immutable"}}}
		}
		if err := checkStructure(old.Data, data); err != nil {
			return Entry{}, err
		}
		if err := checkOktaMappingConflicts(ctx, q, id, data); err != nil {
			return Entry{}, err
		}
	}
	if published != nil && *published {
		if len(old.Data) > StoredRecordByteLimit {
			return Entry{}, storedSizeError()
		}
		if issues := s.validator.ValidateStored(old.Data); len(issues) > 0 {
			return Entry{}, &InvalidError{Issues: issues}
		}
		if _, err := s.canonicalIcons(ctx, q, old.Data); err != nil {
			return Entry{}, err
		}
		if old.Source == SourceOverlay {
			urls, err := publishedCodeRemoteURLs(ctx, q, nil)
			if err != nil {
				return Entry{}, err
			}
			keys := make(map[string]bool, len(urls))
			for _, endpoint := range urls {
				keys[overlayEndpointKey(endpoint)] = true
			}
			remotes, err := endpointRemotes(old.Data)
			if err != nil {
				return Entry{}, err
			}
			for _, remote := range remotes {
				var endpoint string
				if json.Unmarshal(remote["url"], &endpoint) == nil && keys[overlayEndpointKey(endpoint)] {
					return Entry{}, ErrConflict
				}
			}
		}
		if err := checkOktaMappingConflicts(ctx, q, id, old.Data); err != nil {
			return Entry{}, err
		}
	}

	publishedAt := old.PublishedAt
	if published != nil && *published && !old.Published && publishedAt.IsZero() {
		publishedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	// Unpublish must remain possible for invalid historical records.
	if published == nil || *published {
		source := data
		if published != nil {
			source = old.Data
		}
		data, err = canonicalMetadata(source, old.PublishedAt, publishedAt)
		if err != nil {
			return Entry{}, err
		}
	} else {
		data = old.Data
	}
	var result Entry
	if published == nil {
		row, updateErr := q.UpdateEntry(ctx, repo.UpdateEntryParams{ID: id, Data: data, StoredRecordLimit: StoredRecordByteLimit})
		if errors.Is(updateErr, pgx.ErrNoRows) {
			return Entry{}, storedSizeError()
		}
		result, err = entry(row, updateErr)
	} else {
		params := repo.SetEntryPublishedParams{
			ID:        id,
			Published: *published,
			Data:      data,
			PublishedAt: pgtype.Timestamptz{
				Time:             publishedAt,
				InfinityModifier: pgtype.Finite,
				Valid:            !publishedAt.IsZero(),
			},
			StoredRecordLimit: StoredRecordByteLimit,
		}
		row, updateErr := q.SetEntryPublished(ctx, params)
		if errors.Is(updateErr, pgx.ErrNoRows) {
			return Entry{}, storedSizeError()
		}
		result, err = entry(row, updateErr)
	}
	if err != nil {
		return Entry{}, err
	}
	return result, nil
}

// Freeze all positional endpoint inputs, even when no inherited evidence or
// installations exist. Removing evidence never grants permission to rewrite URLs.
func checkStructure(old, updated json.RawMessage) error {
	a, errA := endpointRemotes(old)
	b, errB := endpointRemotes(updated)
	if errA != nil || errB != nil || len(a) != len(b) {
		return fmt.Errorf("%w: /server/remotes", ErrEndpointStructureImmutable)
	}
	for i, r := range a {
		if !equalJSON(r["type"], b[i]["type"]) {
			return fmt.Errorf("%w: /server/remotes/%d/type", ErrEndpointStructureImmutable, i)
		}
		if !equalJSON(r["url"], b[i]["url"]) {
			return fmt.Errorf("%w: /server/remotes/%d/url", ErrEndpointStructureImmutable, i)
		}
		if !equalJSON(r["variables"], b[i]["variables"]) {
			return fmt.Errorf("%w: /server/remotes/%d/variables", ErrEndpointStructureImmutable, i)
		}
	}
	return nil
}

// Match the exact JSON keys used by validation and storage, not Go's
// case-insensitive struct fields. Unknown metadata must not shadow endpoints.
func endpointRemotes(data json.RawMessage) ([]map[string]json.RawMessage, error) {
	var root, server map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("decode registry record: %w", err)
	}
	if raw, ok := root["server"]; ok {
		if err := json.Unmarshal(raw, &server); err != nil {
			return nil, fmt.Errorf("decode registry server: %w", err)
		}
	}
	var remotes []map[string]json.RawMessage
	if raw, ok := server["remotes"]; ok {
		if err := json.Unmarshal(raw, &remotes); err != nil {
			return nil, fmt.Errorf("decode registry remotes: %w", err)
		}
	}
	return remotes, nil
}

func equalJSON(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	var x, y any
	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()
	if da.Decode(&x) != nil || db.Decode(&y) != nil {
		return false
	}
	x, okX := normalizeNumbers(x)
	y, okY := normalizeNumbers(y)
	return okX && okY && reflect.DeepEqual(x, y)
}

// Normalize decimal coefficients without expanding exponents or using floats.
// Work and storage stay linear in the JSON size. The exponent bound exceeds
// PostgreSQL numeric's range, including compensation by an 8 MiB coefficient.
func normalizeNumbers(value any) (any, bool) {
	switch v := value.(type) {
	case json.Number:
		mantissa, exponent, _ := strings.Cut(strings.ToLower(string(v)), "e")
		var power int64
		if exponent != "" {
			var err error
			power, err = strconv.ParseInt(exponent, 10, 64)
			if err != nil || power < -(16<<20) || power > 16<<20 {
				return nil, false
			}
		}
		negative := strings.HasPrefix(mantissa, "-")
		mantissa = strings.TrimPrefix(mantissa, "-")
		if dot := strings.IndexByte(mantissa, '.'); dot >= 0 {
			power -= int64(len(mantissa) - dot - 1)
			mantissa = mantissa[:dot] + mantissa[dot+1:]
		}
		mantissa = strings.TrimLeft(mantissa, "0")
		if mantissa == "" {
			return json.Number("0"), true
		}
		coefficient := strings.TrimRight(mantissa, "0")
		power += int64(len(mantissa) - len(coefficient))
		if negative {
			coefficient = "-" + coefficient
		}
		return json.Number(coefficient + "e" + strconv.FormatInt(power, 10)), true
	case []any:
		for i, child := range v {
			normalized, ok := normalizeNumbers(child)
			if !ok {
				return nil, false
			}
			v[i] = normalized
		}
	case map[string]any:
		for key, child := range v {
			normalized, ok := normalizeNumbers(child)
			if !ok {
				return nil, false
			}
			v[key] = normalized
		}
	}
	return value, true
}

// RecordName returns a record's server name exactly as the registry stores
// and looks it up, or "" when it has none.
func RecordName(raw json.RawMessage) string { return recordName(raw) }

// Match PostgreSQL's exact, case-sensitive server/name JSON path.
func recordName(raw json.RawMessage) string {
	var doc map[string]json.RawMessage
	if json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	var server map[string]json.RawMessage
	if json.Unmarshal(doc["server"], &server) != nil {
		return ""
	}
	var name string
	if json.Unmarshal(server["name"], &name) != nil {
		return ""
	}
	return name
}

func storedSizeError() error {
	return &InvalidError{Issues: []Issue{{Path: "", Message: "stored record exceeds serialized byte limit"}}}
}

// CheckCatalogIconsTx locks the exact revision and validates a full icon replacement without writing.
func (s *Service) CheckCatalogIconsTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, token string, icons CatalogIcons) (Entry, error) {
	old, err := entry(repo.New(tx).LockEntry(ctx, id))
	if err != nil {
		return Entry{}, err
	}
	parsed, err := ParseToken(token)
	if err != nil {
		return Entry{}, err
	}
	if !parsed.Equal(old.UpdatedAt) {
		return Entry{}, ErrConflict
	}
	data, err := WithCatalogIcons(old.Data, icons)
	if err != nil {
		return Entry{}, err
	}
	if err := s.checkCodeIcons(old, data); err != nil {
		return Entry{}, err
	}
	if issues := s.validator.Validate(data); len(issues) > 0 {
		return Entry{}, &InvalidError{Issues: issues}
	}
	if _, err := s.canonicalIcons(ctx, repo.New(tx), data); err != nil {
		return Entry{}, err
	}
	data, err = canonicalMetadata(data, old.PublishedAt, old.PublishedAt)
	if err != nil {
		return Entry{}, err
	}
	size, err := repo.New(tx).SerializedRegistryRecordBytes(ctx, data)
	if err != nil {
		return Entry{}, fmt.Errorf("measure catalog icon replacement: %w", err)
	}
	if size > StoredRecordByteLimit {
		return Entry{}, storedSizeError()
	}
	return old, nil
}

// SetCatalogIconsTx participates in the caller's transaction, including its receipt.
func (s *Service) SetCatalogIconsTx(ctx context.Context, tx pgx.Tx, id uuid.UUID, token string, icons CatalogIcons) (Entry, error) {
	old, err := entry(repo.New(tx).LockEntry(ctx, id))
	if err != nil {
		return Entry{}, err
	}
	data, err := WithCatalogIcons(old.Data, icons)
	if err != nil {
		return Entry{}, err
	}
	return s.mutateTx(ctx, tx, id, token, data, nil, true)
}
