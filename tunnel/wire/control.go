package wire

import "encoding/hex"

// ControlPathPrefix reserves HTTP paths carried over yamux, not a side channel.
const ControlPathPrefix = "/_tunnel/"

// ControlHelloPath is sent by the gateway after registering a session.
const ControlHelloPath = ControlPathPrefix + "hello"

// ControlHandoffPath is sent by a draining gateway. The agent opens a
// replacement session and keeps serving this one until the gateway closes it.
const ControlHandoffPath = ControlPathPrefix + "handoff"

// HandoffCapability announces an agent that answers ControlHandoffPath.
const HandoffCapability = "handoff.v1"

// HeaderHandoffToken carries a per-session secret the agent sends on connect.
// The gateway presents it on ControlHandoffPath, so only the gateway that owns
// the session can move it, whatever paths any gateway version forwards.
const HeaderHandoffToken = "X-Gram-Tunnel-Handoff-Token"

// SupportsHandoff ignores malformed optional headers without rejecting the tunnel.
func SupportsHandoff(capabilities, token string) bool {
	if len(token) != 64 {
		return false
	}
	if _, err := hex.DecodeString(token); err != nil {
		return false
	}
	return hasCapability(capabilities, HandoffCapability)
}

type HelloFrame struct {
	Type      string `json:"type"`
	TunnelID  string `json:"tunnel_id"`
	SessionID string `json:"session_id"`
}
