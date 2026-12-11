package constants

const (
	// DeploymentIdempotencyKeyMaxBytes bounds the caller-supplied
	// Idempotency-Key header for deployment creation. 255 matches standard
	// HTTP Idempotency-Key limits while leaving headroom for UUIDs, ULIDs,
	// git refs, and CI build identifiers.
	DeploymentIdempotencyKeyMaxBytes = 255

	// DeploymentIdempotencyKeyMessage describes valid deployment idempotency
	// key values in API validation errors.
	DeploymentIdempotencyKeyMessage = "must be 1-255 bytes of valid UTF-8 with no control characters"
)
