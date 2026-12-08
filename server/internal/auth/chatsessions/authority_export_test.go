package chatsessions

import "time"

// TestingSetAuthorityClock injects a clock before a test starts using the manager.
func TestingSetAuthorityClock(m *Manager, now func() time.Time) {
	m.authority.now = now
}
