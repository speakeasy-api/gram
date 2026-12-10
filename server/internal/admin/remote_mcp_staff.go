package admin

import "github.com/speakeasy-api/gram/server/internal/remotemcp"

// SetRemoteMCPStaffService installs the remote MCP service staff use to move
// installs between catalogue versions.
func (s *Service) SetRemoteMCPStaffService(service *remotemcp.Service) {
	s.remoteMCPStaff = service
}

// RemoteMCPStaffService exposes it to Admin MCP; nil when not configured.
func (s *Service) RemoteMCPStaffService() *remotemcp.Service { return s.remoteMCPStaff }
