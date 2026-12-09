package catalogue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/assets/blobio"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/repo"
)

// iconSizeLimit bounds how much of a stored icon the export reads.
const iconSizeLimit = 1 << 20

// iconAsset is where an eligible catalogue icon is stored.
type iconAsset struct {
	location      string
	contentLength int64
}

// Snapshot is an environment's registry entries, with the storage location
// of every eligible catalogue icon they reference, read in one read-only,
// repeatable-read transaction. The transaction is finished before Snapshot
// is returned, so slow asset storage reads cannot expire it.
type Snapshot struct {
	// Records are every registry entry and whether catalogue promotion
	// published it.
	Records []ExportRecord

	assetBase *url.URL
	// icons maps each referenced asset to its location, or nil when the
	// asset is not a public catalogue SVG.
	icons map[uuid.UUID]*iconAsset
	// serverIcons maps each asset listed in server.icons to its location,
	// or nil when the asset is not a public PNG.
	serverIcons map[uuid.UUID]*iconAsset
}

// ReadSnapshot reads the snapshot. assetBase is the environment's public
// asset origin; icons are only exported when their stored source is the
// canonical image URL on it.
func ReadSnapshot(ctx context.Context, db *pgxpool.Pool, assetBase *url.URL) (*Snapshot, error) {
	return readSnapshot(ctx, db, assetBase, nil)
}

func readSnapshot(ctx context.Context, db *pgxpool.Pool, assetBase *url.URL, inTx func(pgx.Tx) error) (*Snapshot, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:       pgx.RepeatableRead,
		AccessMode:     pgx.ReadOnly,
		DeferrableMode: pgx.NotDeferrable,
		BeginQuery:     "",
		CommitQuery:    "",
	})
	if err != nil {
		return nil, fmt.Errorf("begin read-only snapshot: %w", err)
	}
	// Never committed: the snapshot only reads.
	defer func() { _ = tx.Rollback(ctx) }()
	if inTx != nil {
		if err := inTx(tx); err != nil {
			return nil, err
		}
	}
	queries := repo.New(tx)

	rows, err := queries.ExportCatalogueEntries(ctx)
	if err != nil {
		return nil, fmt.Errorf("read registry entries: %w", err)
	}
	snap := &Snapshot{
		Records:     make([]ExportRecord, 0, len(rows)),
		assetBase:   assetBase,
		icons:       map[uuid.UUID]*iconAsset{},
		serverIcons: map[uuid.UUID]*iconAsset{},
	}
	for _, row := range rows {
		snap.Records = append(snap.Records, ExportRecord{
			Name:      row.Name,
			Published: row.Published,
			Data:      json.RawMessage(row.Data),
			Promoted:  row.Promoted,
		})
		// Unreadable icon metadata is reported by Export; only resolvable
		// sources need an asset lookup. Slots are decoded the same way
		// Export decodes them, so a valid icon is looked up even when its
		// sibling is malformed.
		root, err := object(row.Data)
		if err != nil {
			continue
		}
		for _, src := range serverIconSources(root) {
			id, err := mcpregistry.CatalogIconAssetID(assetBase, src)
			if err != nil {
				continue
			}
			if _, seen := snap.serverIcons[id]; seen {
				continue
			}
			asset, err := queries.GetCatalogPNGAssetLocation(ctx, id)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				snap.serverIcons[id] = nil
			case err != nil:
				return nil, fmt.Errorf("look up server icon asset: %w", err)
			default:
				snap.serverIcons[id] = &iconAsset{location: asset.Url, contentLength: asset.ContentLength}
			}
		}
		meta, err := object(root["_meta"])
		if err != nil {
			continue
		}
		icons, _ := decodeIconSlots(meta[mcpregistry.IconsNamespace])
		for _, icon := range icons {
			id, err := mcpregistry.CatalogIconAssetID(assetBase, icon.Src)
			if err != nil {
				continue
			}
			if _, seen := snap.icons[id]; seen {
				continue
			}
			asset, err := queries.GetCatalogSVGAssetLocation(ctx, id)
			switch {
			case errors.Is(err, pgx.ErrNoRows):
				snap.icons[id] = nil
			case err != nil:
				return nil, fmt.Errorf("look up icon asset: %w", err)
			default:
				snap.icons[id] = &iconAsset{location: asset.Url, contentLength: asset.ContentLength}
			}
		}
	}
	return snap, nil
}

// IconFetcher reads icons from storage. An icon is read only when its
// metadata names an SVG, its source is the canonical image URL for an asset
// on the asset origin, and that asset was a public catalogue SVG in the
// snapshot, under the same rules the registry applies when an icon is
// saved. Its errors never include the source or storage location, because
// the export report prints them.
func (s *Snapshot) IconFetcher(storage blobio.Reader) IconFetcher {
	return s.fetcher(storage, "image/svg+xml", "an SVG", "SVG", s.icons)
}

// ServerIconFetcher reads PNGs listed in server.icons, under the same rules
// as IconFetcher: PNG metadata, a canonical image URL on the asset origin,
// and a public platform PNG asset in the snapshot.
func (s *Snapshot) ServerIconFetcher(storage blobio.Reader) IconFetcher {
	return s.fetcher(storage, "image/png", "a PNG", "PNG", s.serverIcons)
}

// serverIconSources returns the string src of every server.icons item.
func serverIconSources(root map[string]json.RawMessage) []string {
	server, err := object(root["server"])
	if err != nil {
		return nil
	}
	var icons []json.RawMessage
	if err := json.Unmarshal(server["icons"], &icons); err != nil {
		return nil
	}
	var sources []string
	for _, raw := range icons {
		icon, err := object(raw)
		if err != nil {
			continue
		}
		if src := stringField(icon, "src"); src != "" {
			sources = append(sources, src)
		}
	}
	return sources
}

func (s *Snapshot) fetcher(storage blobio.Reader, mimeType, named, kind string, eligible map[uuid.UUID]*iconAsset) IconFetcher {
	return func(ctx context.Context, icon mcpregistry.CatalogIcon) ([]byte, error) {
		if icon.MimeType != mimeType {
			return nil, fmt.Errorf("icon metadata does not name %s", named)
		}
		id, err := mcpregistry.CatalogIconAssetID(s.assetBase, icon.Src)
		if err != nil {
			return nil, errors.New("icon source is not a canonical asset URL on -asset-url")
		}
		asset, ok := eligible[id]
		if !ok || asset == nil {
			return nil, fmt.Errorf("icon is not a public platform %s asset", kind)
		}
		if asset.contentLength > iconSizeLimit {
			return nil, errors.New("icon is too large")
		}
		location, err := url.Parse(asset.location)
		if err != nil {
			return nil, errors.New("icon asset has an invalid storage location")
		}
		rdr, err := storage.Read(ctx, location)
		if err != nil {
			return nil, errors.New("icon could not be opened in asset storage")
		}
		defer func() { _ = rdr.Close() }()
		data, err := io.ReadAll(io.LimitReader(rdr, iconSizeLimit+1))
		if err != nil {
			return nil, errors.New("icon could not be read from asset storage")
		}
		if len(data) > iconSizeLimit {
			return nil, errors.New("icon is too large")
		}
		return data, nil
	}
}
