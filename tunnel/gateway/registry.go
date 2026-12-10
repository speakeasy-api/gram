package gateway

import (
	"net/http"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/speakeasy-api/gram/tunnel/route"
	"github.com/speakeasy-api/gram/tunnel/wire"
)

// consumerSessionTTL controls idle consumer-session accounting, not yamux session
// lifetime. Expiry drops local affinity/counting state for consumers that have not
// sent a request within this window; their next request re-pins via rendezvous.
const consumerSessionTTL = 5 * time.Minute

// Multiple agents may share a tunnel key. Stable consumer keys stick to one live session;
// requests without a consumer key round-robin across live sessions.
type registry struct {
	mu       sync.RWMutex
	sessions map[string][]*sessEntry
	rr       map[string]uint64 // round-robin cursor per tunnel
	draining bool
}

type sessEntry struct {
	id      string
	keyHash string
	session *yamux.Session
	// proxy is the session-scoped reverse proxy reused across forwards; its
	// transport dials a fresh yamux substream per request, so sharing the
	// instance changes no semantics and avoids a per-forward allocation.
	proxy            http.Handler
	connection       route.Connection
	activeSubstreams int
	consumerSessions map[string]time.Time
	// handoffToken is set for agents that open a replacement session on
	// request; the agent accepts the request only with this token.
	handoffToken string
}

type sessionKey struct {
	id      string
	keyHash string
}

func newRegistry() *registry {
	return &registry{
		sessions: make(map[string][]*sessEntry),
		rr:       make(map[string]uint64),
		draining: false,
	}
}

func (r *registry) add(tunnelID, sessionID, keyHash string, s *yamux.Session, proxy http.Handler, connection route.Connection) func() {
	return r.addSession(tunnelID, sessionID, keyHash, s, proxy, connection, "")
}

func (r *registry) addSession(tunnelID, sessionID, keyHash string, s *yamux.Session, proxy http.Handler, connection route.Connection, handoffToken string) func() {
	entry := &sessEntry{
		id:               sessionID,
		keyHash:          keyHash,
		session:          s,
		proxy:            proxy,
		connection:       connection,
		activeSubstreams: 0,
		consumerSessions: make(map[string]time.Time),
		handoffToken:     handoffToken,
	}
	r.mu.Lock()
	if r.draining {
		r.mu.Unlock()
		_ = s.Close()
		return nil
	}
	r.sessions[tunnelID] = append(r.sessions[tunnelID], entry)
	if _, ok := r.rr[tunnelID]; !ok {
		r.rr[tunnelID] = 0
	}
	r.mu.Unlock()

	return func() {
		r.remove(tunnelID, entry)
	}
}

func (r *registry) remove(tunnelID string, entry *sessEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	list := r.sessions[tunnelID]
	for i, candidate := range list {
		if candidate == entry {
			r.sessions[tunnelID] = append(list[:i], list[i+1:]...)
			break
		}
	}
	if len(r.sessions[tunnelID]) == 0 {
		delete(r.sessions, tunnelID)
		delete(r.rr, tunnelID)
	}
}

func (r *registry) sessionKeys(tunnelID string) []sessionKey {
	r.mu.RLock()
	defer r.mu.RUnlock()

	keys := make([]sessionKey, 0, len(r.sessions[tunnelID]))
	for _, entry := range r.sessions[tunnelID] {
		if !entry.session.IsClosed() {
			keys = append(keys, sessionKey{id: entry.id, keyHash: entry.keyHash})
		}
	}
	return keys
}

func (r *registry) killSession(tunnelID, sessionID string) bool {
	r.mu.Lock()
	var killed *yamux.Session
	list := r.sessions[tunnelID]
	for i, entry := range list {
		if entry.id != sessionID {
			continue
		}
		killed = entry.session
		list = append(list[:i], list[i+1:]...)
		if len(list) == 0 {
			delete(r.sessions, tunnelID)
			delete(r.rr, tunnelID)
		} else {
			r.sessions[tunnelID] = list
		}
		break
	}
	r.mu.Unlock()

	if killed == nil {
		return false
	}
	_ = killed.Close()
	return true
}

func (r *registry) isDraining() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.draining
}

// stopAdmission rejects new sessions while existing ones keep serving.
func (r *registry) stopAdmission() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.draining = true
}

func (r *registry) beginDrain() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.draining = true

	tunnelIDs := make([]string, 0, len(r.sessions))
	for tunnelID := range r.sessions {
		tunnelIDs = append(tunnelIDs, tunnelID)
	}
	return tunnelIDs
}

func (r *registry) liveTunnelIDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	tunnelIDs := make([]string, 0, len(r.sessions))
	for tunnelID := range r.sessions {
		tunnelIDs = append(tunnelIDs, tunnelID)
	}
	return tunnelIDs
}

func (r *registry) connections(tunnelID string, heartbeatAt time.Time) []route.Connection {
	r.mu.Lock()
	defer r.mu.Unlock()

	result := make([]route.Connection, 0, len(r.sessions[tunnelID]))
	for _, entry := range r.sessions[tunnelID] {
		if entry.session.IsClosed() {
			continue
		}
		connection := entry.connection
		connection.LastHeartbeatAt = heartbeatAt
		connection.ActiveSubstreams = entry.activeSubstreams
		connection.ActiveConsumerSessions = pruneConsumerSessions(entry, heartbeatAt)
		result = append(result, connection)
	}
	return result
}

// forwardFailure distinguishes why beginForward could not reserve a session:
// the tunnel has no live sessions at all (stale route — safe to unpublish) vs
// every live session is at its substream cap (healthy but busy — the route
// must stay published).
type forwardFailure int

const (
	forwardReserved forwardFailure = iota
	forwardNoSession
	forwardBusy
)

// beginForward reserves one live session and updates snapshot counters.
//
// exactSessionID, when non-empty, restricts the reservation to that one agent
// session: session-bearing anonymous MCP traffic must land on the exact agent
// whose backend minted the MCP session, so a missing or closed match is
// forwardNoSession (never a spill to a sibling agent) and a match at its
// substream cap is forwardBusy.
func (r *registry) beginForward(tunnelID, consumerSession, exactSessionID string, now time.Time, maxStreamsPerSession int) (*sessEntry, forwardFailure) {
	r.mu.Lock()
	defer r.mu.Unlock()

	list := r.sessions[tunnelID]
	if len(list) == 0 {
		return nil, forwardNoSession
	}
	sawBusy := false
	reserve := func(entry *sessEntry) (*sessEntry, bool) {
		if entry.session.IsClosed() {
			return nil, false
		}
		if maxStreamsPerSession > 0 && entry.activeSubstreams >= maxStreamsPerSession {
			sawBusy = true
			return nil, false
		}
		entry.activeSubstreams++
		if consumerSession != "" {
			if entry.consumerSessions == nil {
				entry.consumerSessions = make(map[string]time.Time)
			}
			entry.consumerSessions[consumerSession] = now.Add(consumerSessionTTL)
		}
		return entry, true
	}
	failure := func() forwardFailure {
		if sawBusy {
			return forwardBusy
		}
		return forwardNoSession
	}

	if exactSessionID != "" {
		for _, entry := range list {
			if entry.id != exactSessionID {
				continue
			}
			if reserved, ok := reserve(entry); ok {
				return reserved, forwardReserved
			}
			return nil, failure()
		}
		return nil, forwardNoSession
	}

	if consumerSession != "" {
		entryByID := make(map[string]*sessEntry, len(list))
		candidates := make([]string, 0, len(list))
		for _, entry := range list {
			entryByID[entry.id] = entry
			candidates = append(candidates, entry.id)
		}
		for _, sessionID := range wire.RendezvousOrder(consumerSession, candidates) {
			if entry, ok := reserve(entryByID[sessionID]); ok {
				return entry, forwardReserved
			}
		}
		return nil, failure()
	}

	start := int(r.rr[tunnelID] % uint64(len(list)))
	r.rr[tunnelID]++
	for i := range list {
		entry := list[(start+i)%len(list)]
		if reserved, ok := reserve(entry); ok {
			return reserved, forwardReserved
		}
	}
	return nil, failure()
}

// finishForward releases the substream slot. Snapshot counters are derived
// from the live fields inside connections(); mirroring them onto
// entry.connection here would be dead stores.
func (r *registry) finishForward(entry *sessEntry, _ time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if entry.activeSubstreams > 0 {
		entry.activeSubstreams--
	}
}

func pruneConsumerSessions(entry *sessEntry, now time.Time) int {
	for consumerSession, expiresAt := range entry.consumerSessions {
		if now.After(expiresAt) {
			delete(entry.consumerSessions, consumerSession)
		}
	}
	return len(entry.consumerSessions)
}

func (r *registry) kill(tunnelID string) int {
	r.mu.Lock()
	list := r.sessions[tunnelID]
	delete(r.sessions, tunnelID)
	delete(r.rr, tunnelID)
	r.mu.Unlock()
	for _, e := range list {
		_ = e.session.Close()
	}
	return len(list)
}

// sessionsSnapshot returns every live session.
func (r *registry) sessionsSnapshot() []*yamux.Session {
	return r.sessionsWhere(func(string, *sessEntry) bool { return true })
}

// earlyCloseSessions returns live sessions that cannot move on their own:
// agents without handoff, and every session of a stranded tunnel.
func (r *registry) earlyCloseSessions(stranded map[string]struct{}) []*yamux.Session {
	return r.sessionsWhere(func(tunnelID string, entry *sessEntry) bool {
		_, isStranded := stranded[tunnelID]
		return entry.handoffToken == "" || isStranded
	})
}

func (r *registry) sessionsWhere(keep func(tunnelID string, entry *sessEntry) bool) []*yamux.Session {
	r.mu.RLock()
	defer r.mu.RUnlock()

	sessions := make([]*yamux.Session, 0)
	for tunnelID, entries := range r.sessions {
		for _, entry := range entries {
			if !entry.session.IsClosed() && keep(tunnelID, entry) {
				sessions = append(sessions, entry.session)
			}
		}
	}
	return sessions
}

type handoffTarget struct {
	session *yamux.Session
	token   string
}

// handoffTunnel lists a tunnel's handoff-capable sessions.
type handoffTunnel struct {
	id      string
	targets []handoffTarget
}

func (r *registry) handoffTunnels() []handoffTunnel {
	r.mu.RLock()
	defer r.mu.RUnlock()

	tunnels := make([]handoffTunnel, 0)
	for tunnelID, entries := range r.sessions {
		tunnel := handoffTunnel{id: tunnelID, targets: nil}
		for _, entry := range entries {
			if entry.handoffToken != "" && !entry.session.IsClosed() {
				tunnel.targets = append(tunnel.targets, handoffTarget{session: entry.session, token: entry.handoffToken})
			}
		}
		if len(tunnel.targets) > 0 {
			tunnels = append(tunnels, tunnel)
		}
	}
	return tunnels
}

func (r *registry) activeSessions() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	n := 0
	for _, list := range r.sessions {
		n += len(list)
	}
	return n
}
