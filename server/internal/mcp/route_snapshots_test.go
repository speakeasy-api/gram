package mcp_test

import (
	"context"
	"sync"
	"time"

	"github.com/speakeasy-api/gram/tunnel/route"
)

// snapshotRouteTable adds owner-keyed connection snapshots to the in-memory
// route table, as the Redis store used in production provides.
type snapshotRouteTable struct {
	*route.RouteTable

	mu        sync.Mutex
	snapshots map[string]map[string][]route.Connection
}

func newSnapshotRouteTable() *snapshotRouteTable {
	return &snapshotRouteTable{
		RouteTable: route.NewRouteTable(),
		mu:         sync.Mutex{},
		snapshots:  make(map[string]map[string][]route.Connection),
	}
}

func (s *snapshotRouteTable) PublishConnections(_ context.Context, tunnelID, owner string, connections []route.Connection, _ time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.snapshots[tunnelID] == nil {
		s.snapshots[tunnelID] = make(map[string][]route.Connection)
	}
	s.snapshots[tunnelID][owner] = append([]route.Connection(nil), connections...)
	return nil
}

func (s *snapshotRouteTable) Connections(ctx context.Context, tunnelID string) ([]route.Connection, error) {
	byOwner, err := s.ConnectionsByOwner(ctx, tunnelID)
	if err != nil {
		return nil, err
	}
	var connections []route.Connection
	for _, ownerConnections := range byOwner {
		connections = append(connections, ownerConnections...)
	}
	return connections, nil
}

func (s *snapshotRouteTable) ConnectionsByOwner(_ context.Context, tunnelID string) (map[string][]route.Connection, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	byOwner := make(map[string][]route.Connection, len(s.snapshots[tunnelID]))
	for owner, connections := range s.snapshots[tunnelID] {
		byOwner[owner] = append([]route.Connection(nil), connections...)
	}
	return byOwner, nil
}

func (s *snapshotRouteTable) DeleteConnectionOwner(_ context.Context, tunnelID, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.snapshots[tunnelID], owner)
	return nil
}

func (s *snapshotRouteTable) DeleteConnections(_ context.Context, tunnelID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.snapshots, tunnelID)
	return nil
}

var _ route.RuntimeStore = (*snapshotRouteTable)(nil)
var _ route.ConnectionOwnerStore = (*snapshotRouteTable)(nil)
