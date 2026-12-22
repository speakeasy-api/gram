package mcpconnectionattempts

import (
	"hash/maphash"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/simplelru"
	"golang.org/x/time/rate"

	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	// onceKeyBurst lets a short retry loop record before the per-key rate applies.
	onceKeyBurst = 5

	// onceKeyInterval is about one row per minute for a repeating key.
	onceKeyInterval = time.Minute

	// onceOrgBurst and onceOrgPerSecond cap one organization's rows across keys per replica.
	// The writer takes 500 rows a flush, so one organization can't fill the shared queue.
	onceOrgBurst     = 200
	onceOrgPerSecond = 10

	// onceQueueShareNumerator and onceQueueShareDenominator give Once and Start rows 3/4 of the
	// queue, so a burst across organizations can't crowd out Step and End.
	onceQueueShareNumerator   = 3
	onceQueueShareDenominator = 4

	// onceMaxKeys bounds memory to about 10 MiB, one template row per key, plus the client places.
	onceMaxKeys = 10_000

	// onceMaxOrgs bounds the per-organization ceilings the same way.
	onceMaxOrgs = 2_000

	// oncePendingPerPass bounds one periodic pass, so it holds the lock only briefly.
	oncePendingPerPass = 1_000

	// onceMaxClients bounds the clients and networks one row shape folds apart. More fold together.
	onceMaxClients = 8

	// onceClientIdle frees a client's place once its key's burst has refilled.
	onceClientIdle = onceKeyBurst * onceKeyInterval
)

// onceAddressSeed keys the address hash for this process only.
var onceAddressSeed = maphash.MakeSeed()

// onceKey is what one repeating single-request row looks like, from one client on one network.
type onceKey struct {
	onceShape

	client onceClient

	// overflow keeps rows past a shape's places apart from rows that carry no client.
	overflow bool
}

// onceClient is what the writer reads client_family, client_version and device_key from.
// A session's reported name is read on the writer, so it does not split the key.
type onceClient struct {
	family  string
	version string

	// address is a hash of the client IP, so the key holds no address.
	address uint64
}

// onceShape is a row's key without its client.
type onceShape struct {
	organizationID string
	serverID       string
	step           string
	what           string
	subject        string
	providerHost   string
	memberID       string
	method         string
	cause          string
	fold           string

	// remoteSessionClientID keeps two service connections' repeats apart.
	remoteSessionClientID string

	// remoteSessionIssuerID keeps two outbound authorization servers on one host apart.
	remoteSessionIssuerID string

	appKey    string
	appFamily string
}

// onceClients are the clients a shape folded apart lately, with each one's last row.
type onceClients struct {
	clients []onceClient
	seen    []time.Time
}

// onceEntry is one key's limit and the rows it has held back.
type onceEntry struct {
	limiter  *rate.Limiter
	pending  uint32
	template Row

	// foldID is the id every row held back since the last write folds into, and is written with.
	foldID uuid.UUID
}

// onceDecision is what happened to one row.
type onceDecision struct {
	// allowed says the row may go on.
	allowed bool

	// repeats is how many held-back rows it stands for.
	repeats uint32

	// lost is how many held-back rows evicted keys took with them.
	lost int

	// foldID is the attempt id the row is stored under when it folds: held back, or carrying repeats.
	foldID uuid.UUID

	// overflow says the row shares its shape's overflow key, so it names no client.
	overflow bool
}

// onceLimiter holds back Once rows, which have no proof of a real flow behind them, and
// keeps their count so true totals survive. It does no I/O, so its lock is only held briefly.
type onceLimiter struct {
	mu          sync.Mutex
	keys        *simplelru.LRU[onceKey, *onceEntry]
	orgs        *simplelru.LRU[string, *rate.Limiter]
	clients     *simplelru.LRU[onceShape, *onceClients]
	withPending map[onceKey]struct{}
	lost        int
}

func newOnceLimiter() *onceLimiter {
	l := &onceLimiter{mu: sync.Mutex{}, keys: nil, orgs: nil, clients: nil, withPending: map[onceKey]struct{}{}, lost: 0}
	keys, keysErr := simplelru.NewLRU(onceMaxKeys, func(key onceKey, entry *onceEntry) {
		l.lost += int(entry.pending)
		delete(l.withPending, key)
	})
	orgs, orgsErr := simplelru.NewLRU[string, *rate.Limiter](onceMaxOrgs, nil)
	// A shape that leaves takes its keys along, so keys held stay within its places.
	clients, clientsErr := simplelru.NewLRU(onceMaxKeys, func(shape onceShape, seen *onceClients) {
		for _, client := range seen.clients {
			l.keys.Remove(onceKey{onceShape: shape, client: client, overflow: false})
		}
		l.keys.Remove(onceKey{onceShape: shape, client: onceClient{family: "", version: "", address: 0}, overflow: true})
	})
	if keysErr != nil || orgsErr != nil || clientsErr != nil {
		// Only a non-positive size fails, and these are constants.
		panic("connection attempt limiter sizes must be positive")
	}
	l.keys, l.orgs, l.clients = keys, orgs, clients
	return l
}

// onceSubject is the subject a row folds by. Anonymous subjects and refused ones anyone can mint
// can't tell callers apart, so they fold.
func onceSubject(row Row) string {
	if strings.HasPrefix(row.SubjectURN, string(urn.SessionSubjectKindAnonymous)+":") || row.foldSubjects != "" {
		return ""
	}
	return row.SubjectURN
}

func onceShapeOf(row Row) onceShape {
	what := row.Reason
	if what == "" {
		what = row.StepResult
	}
	return onceShape{organizationID: row.OrganizationID, serverID: row.ServerID, step: row.Step, what: what, subject: onceSubject(row), providerHost: row.ProviderHost, memberID: row.MemberID, method: row.foldMethod, cause: row.foldCause, fold: row.foldSubjects, remoteSessionClientID: row.RemoteSessionClientID, remoteSessionIssuerID: row.RemoteSessionIssuerID, appKey: row.AppKey, appFamily: row.client.appFamily}
}

// onceKeyOf is a row's key before places are checked. It reads the User-Agent, so call it outside the lock.
func onceKeyOf(row Row) onceKey {
	client := onceClient{family: "", version: "", address: 0}
	if row.client.ipAddress != "" {
		client.address = maphash.String(onceAddressSeed, row.client.ipAddress)
	}
	family, version := row.client.fromRequest("", "", false, "")
	client.family, client.version = family, strings.Clone(version)
	return onceKey{onceShape: onceShapeOf(row), client: client, overflow: false}
}

// placed keeps a shape's rows apart by client and network, up to onceMaxClients at a time.
// Past that they share the overflow key, which names no client.
func (l *onceLimiter) placed(key onceKey, now time.Time) (onceKey, bool) {
	none := onceClient{family: "", version: "", address: 0}
	if key.client == none || l.admitClient(key.onceShape, key.client, now) {
		return key, false
	}
	return onceKey{onceShape: key.onceShape, client: none, overflow: true}, true
}

// admitClient reports whether client has, or can take, one of shape's places.
func (l *onceLimiter) admitClient(shape onceShape, client onceClient, now time.Time) bool {
	seen, ok := l.clients.Get(shape)
	if !ok {
		seen = &onceClients{clients: nil, seen: nil}
		l.clients.Add(shape, seen)
	}
	idle := -1
	for i, c := range seen.clients {
		if c == client {
			seen.seen[i] = now
			return true
		}
		if idle < 0 && now.Sub(seen.seen[i]) >= onceClientIdle && l.releasable(onceKey{onceShape: shape, client: c, overflow: false}) {
			idle = i
		}
	}
	switch {
	case len(seen.clients) < onceMaxClients:
		seen.clients, seen.seen = append(seen.clients, client), append(seen.seen, now)
	case idle >= 0:
		l.keys.Remove(onceKey{onceShape: shape, client: seen.clients[idle], overflow: false})
		seen.clients[idle], seen.seen[idle] = client, now
	default:
		return false
	}
	return true
}

// releasable is a key with no held-back count, so dropping it loses nothing.
func (l *onceLimiter) releasable(key onceKey) bool {
	entry, ok := l.keys.Peek(key)
	return !ok || entry.pending == 0
}

// dropClient clears what names a row's client and network, for an overflow row that stands for many.
// The app key stays, so the app is still known.
func (row *Row) dropClient() {
	row.client = requestClient{present: false, userAgent: "", ipAddress: "", appFamily: "", reported: nil}
}

func (l *onceLimiter) entry(key onceKey) *onceEntry {
	entry, ok := l.keys.Get(key)
	if !ok {
		entry = &onceEntry{limiter: rate.NewLimiter(rate.Every(onceKeyInterval), onceKeyBurst), pending: 0, template: Row{}, foldID: uuid.Nil} //nolint:exhaustruct_v5 // the zero row until one is held back
		l.keys.Add(key, entry)
	}
	return entry
}

func (l *onceLimiter) org(organizationID string) *rate.Limiter {
	org, ok := l.orgs.Get(organizationID)
	if !ok {
		org = rate.NewLimiter(onceOrgPerSecond, onceOrgBurst)
		l.orgs.Add(organizationID, org)
	}
	return org
}

func (l *onceLimiter) hold(key onceKey, entry *onceEntry, row Row) uuid.UUID {
	if entry.pending == 0 {
		entry.foldID = row.AttemptID
	}
	entry.pending++
	entry.template = row
	l.withPending[key] = struct{}{}
	return entry.foldID
}

func (l *onceLimiter) takeLost() int {
	lost := l.lost
	l.lost = 0
	return lost
}

// take decides one row. A row held back by either limit spends from neither, and is counted on its key.
func (l *onceLimiter) take(row Row, now time.Time) onceDecision {
	key := onceKeyOf(row)

	l.mu.Lock()
	defer l.mu.Unlock()

	key, overflow := l.placed(key, now)
	if overflow {
		row.dropClient()
	}
	entry := l.entry(key)
	reservation := entry.limiter.ReserveN(now, 1)
	if reservation.DelayFrom(now) > 0 {
		reservation.CancelAt(now)
		foldID := l.hold(key, entry, row)
		return onceDecision{allowed: false, repeats: 0, lost: l.takeLost(), foldID: foldID, overflow: overflow}
	}
	if !l.org(row.OrganizationID).AllowN(now, 1) {
		reservation.CancelAt(now)
		foldID := l.hold(key, entry, row)
		return onceDecision{allowed: false, repeats: 0, lost: l.takeLost(), foldID: foldID, overflow: overflow}
	}
	repeats, foldID := entry.pending, entry.foldID
	entry.pending = 0
	entry.foldID = uuid.Nil
	entry.template = Row{} //nolint:exhaustruct_v5 // drops the held-back row
	delete(l.withPending, key)
	return onceDecision{allowed: true, repeats: repeats, lost: l.takeLost(), foldID: foldID, overflow: overflow}
}

// allowOrganization spends from the organization's ceiling alone, for a Start row.
func (l *onceLimiter) allowOrganization(organizationID string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.org(organizationID).AllowN(now, 1)
}

// holdBack counts a row another limit refused. Its decision holds any count lost to eviction and the id it folds into.
func (l *onceLimiter) holdBack(row Row, now time.Time) onceDecision {
	key := onceKeyOf(row)

	l.mu.Lock()
	defer l.mu.Unlock()

	key, overflow := l.placed(key, now)
	if overflow {
		row.dropClient()
	}
	foldID := l.hold(key, l.entry(key), row)
	return onceDecision{allowed: false, repeats: 0, lost: l.takeLost(), foldID: foldID, overflow: overflow}
}

// pendingRows returns one row per key with a held-back count, for bursts that stopped. The row
// is one of those held back, so it stands for the rest. A periodic pass stays within the
// organization's ceiling, and the last pass, at shutdown, takes everything.
func (l *onceLimiter) pendingRows(now time.Time, last bool) []Row {
	l.mu.Lock()
	defer l.mu.Unlock()

	var rows []Row
	for key := range l.withPending {
		if !last && len(rows) >= oncePendingPerPass {
			break
		}
		entry, ok := l.keys.Peek(key)
		if !ok {
			delete(l.withPending, key)
			continue
		}
		if !last && !l.org(key.organizationID).AllowN(now, 1) {
			continue
		}
		row := entry.template
		row.Repeats = entry.pending - 1
		row.AttemptID = entry.foldID
		entry.pending = 0
		entry.foldID = uuid.Nil
		entry.template = Row{} //nolint:exhaustruct_v5 // drops the held-back row
		delete(l.withPending, key)
		rows = append(rows, row)
	}
	return rows
}
