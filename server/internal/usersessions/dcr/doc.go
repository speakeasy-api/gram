// Package dcr holds the shared vocabulary of RFC 7591 Dynamic Client
// Registration on Speakeasy's authorization servers: the admission policy
// that decides whether a registration endpoint accepts new clients, the
// outcome and reason dimensions that registration metrics record, and the
// dcr.registrations instrument that counts registrations on inbound session
// issuers.
//
// It is deliberately a leaf: it imports nothing from usersessions, mcp, or
// platformmcp, so every authorization server can import it.
//
// Layout is one concern per file:
//
//   - outcome.go: Outcome and Reason, the dimensions of registration metrics
//   - mode.go: Mode, the admission policy for registration
//   - attachment_scope.go: IssuerAttachmentScope, the id-free owner kind of
//     the issuer a registration targets
//   - metrics.go: the dcr.registrations instrument
//   - body_read.go: ClientEndedBodyRead, which tells a caller that stopped
//     sending its request body apart from a read that ran out of time
package dcr
