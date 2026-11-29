// Package dcr holds what RFC 7591 Dynamic Client Registration on a user
// session issuer needs beyond request validation: the issuer's admission
// policy, the outcome vocabulary of a registration request, and the
// dcr.registrations instrument that counts them.
//
// It is deliberately a leaf: it imports nothing from usersessions or mcp. The
// management API in usersessions and the registration handler in mcp both
// import it, so it cannot import either of them back.
//
// Layout is one concern per file:
//
//   - outcome.go: Outcome and Reason, the dimensions of dcr.registrations
//   - attachment_scope.go: IssuerAttachmentScope, the id-free owner kind of
//     the issuer a registration targets
//   - metrics.go: the dcr.registrations instrument
//   - mode.go: Mode, the per-issuer admission policy for registration
package dcr
