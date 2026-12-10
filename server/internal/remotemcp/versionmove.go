package remotemcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/guardian"
	"github.com/speakeasy-api/gram/server/internal/mcpregistry/catalogue"
	"github.com/speakeasy-api/gram/server/internal/mcpservers/upstreamclients/authclientbackfill"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/proxy"
	"github.com/speakeasy-api/gram/server/internal/remotemcp/repo"
	"github.com/speakeasy-api/gram/server/internal/shadowmcp/admission"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

// ErrNotOnVersion means a server is neither on the version a move starts from
// nor already on the version it moves to.
var ErrNotOnVersion = errors.New("server is not on the catalogue version the move starts from")

// ErrProjectNotInOrganization means the named project is not a live project
// of the named organization.
var ErrProjectNotInOrganization = errors.New("no live project with that ID in that organization")

// errUnchanged stops a save that has nothing to do.
var errUnchanged = errors.New("server is already on the target version")

// versionMoveRefreshBudget bounds the post-commit sign-in display refresh of
// a whole move, so the caller always gets its receipt.
const versionMoveRefreshBudget = 15 * time.Second

// versionInstallPage is how many candidate rows a listing reads at a time.
const versionInstallPage = 500

// NewStaffService serves the staff paths that change customer servers
// outside a customer session, such as catalogue version moves. It holds no
// session, authorization or header dependencies, so it cannot serve the
// customer API. A move goes through the same distribution admission check as
// a customer URL change, so it is refused when the organization's admission
// policy would refuse the new URL.
func NewStaffService(logger *slog.Logger, db *pgxpool.Pool, policy *guardian.Policy, auditLogger *audit.Logger) *Service {
	return &Service{
		tracer:                nil,
		logger:                logger.With(attr.SlogComponent("remotemcp")),
		db:                    db,
		auth:                  nil,
		authz:                 nil,
		headers:               nil,
		policy:                policy,
		audit:                 auditLogger,
		provisioning:          nil,
		distributionAdmission: admission.NewGuard(),
		features:              nil,
		serverURL:             nil,
		beforeClaim:           nil,
		beforeScopePinLock:    nil,
		catalogueEntries:      nil,
	}
}

// versionCatalogue is the catalogue a move reads, with every remote URL
// mapped to the entry versions that list it.
type versionCatalogue struct {
	entries []catalogue.Entry
	byURL   map[string][]remoteOrigin
}

// embeddedVersionCatalogue is built once: the embedded catalogue is fixed for
// the life of the process, and server reads consult it.
var embeddedVersionCatalogue = sync.OnceValues(func() (versionCatalogue, error) {
	entries, err := catalogue.Load()
	if err != nil {
		return versionCatalogue{}, fmt.Errorf("read catalogue: %w", err)
	}
	return newVersionCatalogue(entries)
})

func (s *Service) loadVersionCatalogue() (versionCatalogue, error) {
	if s.catalogueEntries == nil {
		return embeddedVersionCatalogue()
	}
	return newVersionCatalogue(s.catalogueEntries)
}

func newVersionCatalogue(entries []catalogue.Entry) (versionCatalogue, error) {
	byURL, err := remotesByURL(entries)
	if err != nil {
		return versionCatalogue{}, err
	}
	return versionCatalogue{entries: entries, byURL: byURL}, nil
}

func (c versionCatalogue) version(entry, version string) (catalogue.EntryVersion, error) {
	v, ok, err := catalogue.FindVersion(c.entries, entry, version)
	if err != nil {
		return catalogue.EntryVersion{}, fmt.Errorf("read catalogue: %w", err)
	}
	if !ok {
		return catalogue.EntryVersion{}, fmt.Errorf("the catalogue has no %s version %s", entry, version)
	}
	return v, nil
}

// plan checks that installs can move from one version of an entry to
// another without signing in again.
func (c versionCatalogue) plan(entry, from, to string) (VersionMovePlan, error) {
	if from == to {
		return VersionMovePlan{}, errors.New("the versions are the same")
	}
	fromVersion, err := c.version(entry, from)
	if err != nil {
		return VersionMovePlan{}, err
	}
	toVersion, err := c.version(entry, to)
	if err != nil {
		return VersionMovePlan{}, err
	}
	if changed := fromVersion.AuthChanges(toVersion); len(changed) > 0 {
		return VersionMovePlan{}, fmt.Errorf("sign-in settings differ between the versions (%s): installs must be reinstalled, not moved", strings.Join(changed, ", "))
	}
	for _, remote := range toVersion.Remotes {
		if strings.Contains(remote.URL, "{") {
			return VersionMovePlan{}, errors.New("the target version has a templated URL, which needs per-install values: move these installs by hand")
		}
	}
	return VersionMovePlan{From: fromVersion, To: toVersion, origins: c.byURL}, nil
}

// VersionMovePlan is a checked move from one version of a catalogue entry to
// another. Prepare it before the write transaction: it validates the target
// URLs, which can resolve DNS.
type VersionMovePlan struct {
	From, To catalogue.EntryVersion

	origins map[string][]remoteOrigin
}

// PrepareVersionMove checks that installs can move from one version of an
// entry to another without signing in again, and that every target URL is
// one a remote MCP server may use.
func (s *Service) PrepareVersionMove(ctx context.Context, entry, from, to string) (VersionMovePlan, error) {
	cat, err := s.loadVersionCatalogue()
	if err != nil {
		return VersionMovePlan{}, err
	}
	plan, err := cat.plan(entry, from, to)
	if err != nil {
		return VersionMovePlan{}, err
	}
	for _, remote := range plan.To.Remotes {
		if _, err := proxy.ValidateRemoteMCPURL(ctx, s.policy, remote.URL); err != nil {
			return VersionMovePlan{}, fmt.Errorf("target URL is not allowed: %w", err)
		}
	}
	return plan, nil
}

// destination picks the remote of p.To that a server on p.From moves to: the
// remote with the server's own URL if p.To still lists it, otherwise the only
// remote of the same transport. It refuses a server whose transport is not
// its catalogue remote's, a choice between several remotes, and a remote
// whose header definitions change, because the server's configured header
// values may no longer fit.
func (p VersionMovePlan) destination(server installedServer) (catalogue.Remote, error) {
	var none catalogue.Remote
	if _, ok := matchingRemote(server, p.From, p.origins); !ok {
		return none, ErrNotOnVersion
	}
	key := normalizeRemoteURL(server.url)
	// The source is the remote with the server's URL and transport. Header
	// definitions are compared against it, so it has to be the only one.
	sources := remotesAt(p.From.Remotes, key, server.transport)
	switch len(sources) {
	case 0:
		return none, fmt.Errorf("version %s lists its URL only for another transport: move it by hand", p.From.Version)
	case 1:
	default:
		return none, fmt.Errorf("version %s lists its URL more than once for %s: move it by hand", p.From.Version, server.transport)
	}
	from := sources[0]
	var sameType []catalogue.Remote
	for _, remote := range p.To.Remotes {
		if remote.Type == from.Type {
			sameType = append(sameType, remote)
		}
	}
	var next catalogue.Remote
	if targets := remotesAt(p.To.Remotes, key, from.Type); len(targets) > 1 {
		return none, fmt.Errorf("version %s lists the server's URL more than once for %s: move it by hand", p.To.Version, from.Type)
	} else if len(targets) == 1 {
		next = targets[0]
	} else {
		switch len(sameType) {
		case 0:
			return none, fmt.Errorf("version %s has no %s remote", p.To.Version, from.Type)
		case 1:
			next = sameType[0]
		default:
			return none, fmt.Errorf("version %s has several %s remotes and none is the server's URL: move it by hand", p.To.Version, from.Type)
		}
	}
	if !from.SameHeaders(next) {
		return none, errors.New("its remote's headers change between the versions: reinstall it")
	}
	return next, nil
}

// VersionMoveTarget names exactly which servers move and who moves them.
type VersionMoveTarget struct {
	OrganizationID   string
	ProjectID        uuid.UUID
	ServerIDs        []uuid.UUID
	Actor            urn.Principal
	ActorDisplayName *string
}

// MovedServer is one server's outcome.
type MovedServer struct {
	ServerID uuid.UUID
	// Moved is false when the server was already on the target version.
	Moved         bool
	BeforeURL     string
	AfterURL      string
	BeforeVersion string
	AfterVersion  string
}

// VersionMove is an applied move that has not committed yet. Call
// RefreshAfterCommit once the transaction commits.
type VersionMove struct {
	Servers []MovedServer

	service *Service
	scope   writeScope
	saved   []savedServer
}

// ApplyVersionMoveTx moves each named server in tx. A server already on the
// target version is left alone, so a repeated move is safe. Any other server
// not on the starting version fails the whole move with ErrNotOnVersion.
// Every server is saved through the same path as a customer URL change. The
// project stays share-locked until tx ends, so it can't be deleted mid-move.
func (s *Service) ApplyVersionMoveTx(ctx context.Context, tx pgx.Tx, plan VersionMovePlan, target VersionMoveTarget) (*VersionMove, error) {
	scope := writeScope{
		organizationID:   target.OrganizationID,
		projectID:        target.ProjectID,
		actor:            target.Actor,
		actorDisplayName: target.ActorDisplayName,
	}
	logger := s.logger.With(attr.SlogProjectID(target.ProjectID.String()))
	// The EMA writer scope comes before the project row lock, in the order
	// provisioning takes them, so the two can't deadlock. saveServerTx takes
	// it again, which is a no-op inside the same transaction.
	if err := authclientbackfill.LockEMAWriterScope(ctx, tx, target.OrganizationID, []uuid.UUID{target.ProjectID}); err != nil {
		return nil, fmt.Errorf("lock EMA writer scope: %w", err)
	}
	// Staff name the project, so check it belongs to the organization the
	// locks, audit events and admission check are scoped to.
	inOrganization, err := repo.New(tx).LiveProjectInOrganization(ctx, repo.LiveProjectInOrganizationParams{ProjectID: target.ProjectID, OrganizationID: target.OrganizationID})
	if err != nil {
		return nil, fmt.Errorf("check project organization: %w", err)
	}
	if !inOrganization {
		return nil, ErrProjectNotInOrganization
	}
	move := &VersionMove{Servers: make([]MovedServer, 0, len(target.ServerIDs)), service: s, scope: scope, saved: nil}
	origin := CatalogueOrigin{
		Specifier: pgtype.Text{String: plan.To.Name, Valid: true},
		Version:   pgtype.Text{String: plan.To.Version, Valid: true},
	}
	for _, serverID := range target.ServerIDs {
		var before repo.RemoteMcpServer
		saved, err := s.saveServerTx(ctx, tx, logger, scope, serverID, func(existing repo.RemoteMcpServer) (serverChange, error) {
			before = existing
			if onVersion(installOf(existing), plan.To, plan.origins) {
				return serverChange{}, errUnchanged
			}
			next, err := plan.destination(installOf(existing))
			if err != nil {
				return serverChange{}, fmt.Errorf("server %s: %w", serverID, err)
			}
			return serverChange{name: existing.Name, transportType: next.Type, url: next.URL, origin: &origin}, nil
		})
		if errors.Is(err, errUnchanged) {
			move.Servers = append(move.Servers, MovedServer{
				ServerID: serverID, Moved: false, BeforeURL: before.Url, AfterURL: before.Url,
				BeforeVersion: before.RegistryVersion.String, AfterVersion: before.RegistryVersion.String,
			})
			continue
		}
		if err != nil {
			return nil, err
		}
		move.saved = append(move.saved, saved)
		move.Servers = append(move.Servers, MovedServer{
			ServerID: serverID, Moved: true, BeforeURL: saved.before.Url, AfterURL: saved.after.Url,
			BeforeVersion: saved.before.RegistryVersion.String, AfterVersion: plan.To.Version,
		})
	}
	return move, nil
}

// RefreshAfterCommit reads each moved server's protected resource document
// and fills the sign-in display of the clients that moved with it. Best
// effort, as after a customer URL change, and bounded for the whole move:
// servers the budget doesn't reach keep their bare claim until their next
// save.
func (m *VersionMove) RefreshAfterCommit(ctx context.Context) {
	if len(m.saved) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, versionMoveRefreshBudget)
	defer cancel()
	logger := m.service.logger.With(attr.SlogProjectID(m.scope.projectID.String()))
	for i, saved := range m.saved {
		if ctx.Err() != nil {
			logger.WarnContext(ctx, "catalogue version move refresh ran out of time", attr.SlogValueInt(len(m.saved)-i))
			return
		}
		m.service.refreshProtectedResourceDisplay(ctx, logger, m.scope, saved.after.ID, saved.after.Url, saved.claimed)
	}
}

// VersionInstallQuery selects one page of servers on a version.
type VersionInstallQuery struct {
	Entry, Version string
	// ToVersion, when set, previews each server's move to that version.
	ToVersion string
	// After continues from the last server ID of the previous page.
	After uuid.UUID
	Limit int
}

// VersionInstall is a server that a move from a version would act on.
type VersionInstall struct {
	OrganizationID string
	ProjectID      uuid.UUID
	ServerID       uuid.UUID
	// Recorded is true when the install recorded the version itself, false
	// when only its URL matches one of the version's remotes.
	Recorded bool
	// RemoteType is the transport of the version remote the server uses.
	RemoteType string
	URL        string
	// TargetURL is the URL a move to the query's ToVersion would set. It is
	// empty when no ToVersion was given or the move would refuse the server.
	TargetURL string
	// Refusal is why a move to ToVersion would refuse the server.
	Refusal string
}

// ListVersionInstalls finds, across organizations, the servers on one
// version of an entry, in server ID order: those that recorded it, and
// unrecorded ones whose URL no other entry version lists. Servers are
// matched with the rule a move uses, so every one listed is one a move would
// act on. It returns at most query.Limit installs and reports whether more
// exist.
func (s *Service) ListVersionInstalls(ctx context.Context, query VersionInstallQuery) ([]VersionInstall, bool, error) {
	cat, err := s.loadVersionCatalogue()
	if err != nil {
		return nil, false, err
	}
	v, err := cat.version(query.Entry, query.Version)
	if err != nil {
		return nil, false, err
	}
	var preview *VersionMovePlan
	if query.ToVersion != "" {
		plan, err := cat.plan(query.Entry, query.Version, query.ToVersion)
		if err != nil {
			return nil, false, fmt.Errorf("can't move to %s: %w", query.ToVersion, err)
		}
		preview = &plan
	}
	q := repo.New(s.db)
	installs := make([]VersionInstall, 0, query.Limit)
	after := query.After
	for {
		rows, err := q.ListCatalogueVersionServers(ctx, repo.ListCatalogueVersionServersParams{
			After:             after,
			RegistrySpecifier: query.Entry,
			RegistryVersion:   query.Version,
			RowLimit:          versionInstallPage,
		})
		if err != nil {
			return nil, false, fmt.Errorf("list version installs: %w", err)
		}
		for _, row := range rows {
			after = row.ID
			server := installedServer{url: row.Url, transport: row.TransportType, specifier: row.RegistrySpecifier, version: row.RegistryVersion}
			remote, ok := matchingRemote(server, v, cat.byURL)
			if !ok {
				continue
			}
			if len(installs) == query.Limit {
				return installs, true, nil
			}
			install := VersionInstall{
				OrganizationID: row.OrganizationID,
				ProjectID:      row.ProjectID,
				ServerID:       row.ID,
				Recorded:       row.RegistrySpecifier.Valid,
				RemoteType:     remote.Type,
				URL:            row.Url,
				TargetURL:      "",
				Refusal:        "",
			}
			if preview != nil {
				if next, err := preview.destination(server); err != nil {
					install.Refusal = err.Error()
				} else {
					install.TargetURL = next.URL
				}
			}
			installs = append(installs, install)
		}
		if len(rows) < versionInstallPage {
			return installs, false, nil
		}
	}
}

// installedServer is what version matching reads from a server.
type installedServer struct {
	url, transport     string
	specifier, version pgtype.Text
}

func installOf(server repo.RemoteMcpServer) installedServer {
	return installedServer{url: server.Url, transport: server.TransportType, specifier: server.RegistrySpecifier, version: server.RegistryVersion}
}

// onVersion reports whether a server is recorded at v and uses one of its
// remotes.
func onVersion(server installedServer, v catalogue.EntryVersion, origins map[string][]remoteOrigin) bool {
	if server.specifier.String != v.Name || server.version.String != v.Version {
		return false
	}
	_, ok := matchingRemote(server, v, origins)
	return ok
}

// remotesAt returns the remotes with the given normalized URL and transport.
func remotesAt(remotes []catalogue.Remote, key, transport string) []catalogue.Remote {
	var out []catalogue.Remote
	for _, r := range remotes {
		if r.Type == transport && normalizeRemoteURL(r.URL) == key {
			out = append(out, r)
		}
	}
	return out
}

// matchingRemote finds the remote of v a server uses. A server recorded at
// another entry or version never matches. An unrecorded one matches only
// when no other entry version lists its URL, the rule the backfill uses.
func matchingRemote(server installedServer, v catalogue.EntryVersion, origins map[string][]remoteOrigin) (catalogue.Remote, bool) {
	var none catalogue.Remote
	key := normalizeRemoteURL(server.url)
	if key == "" {
		return none, false
	}
	if server.specifier.Valid || server.version.Valid {
		if server.specifier.String != v.Name || server.version.String != v.Version {
			return none, false
		}
	} else if listed := origins[key]; len(listed) != 1 || listed[0] != (remoteOrigin{name: v.Name, version: v.Version}) {
		return none, false
	}
	i := slices.IndexFunc(v.Remotes, func(r catalogue.Remote) bool { return normalizeRemoteURL(r.URL) == key })
	if i < 0 {
		return none, false
	}
	return v.Remotes[i], true
}
