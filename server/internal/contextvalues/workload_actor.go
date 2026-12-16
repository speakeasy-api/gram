package contextvalues

import "context"

type workloadActorUIDKey struct{}

// WithWorkloadActorUID records the verified Substrate actor incarnation.
func WithWorkloadActorUID(ctx context.Context, uid string) context.Context {
	return context.WithValue(ctx, workloadActorUIDKey{}, uid)
}

// WorkloadActorUID is empty for credentials without a verified actor claim.
func WorkloadActorUID(ctx context.Context) string {
	uid, _ := ctx.Value(workloadActorUIDKey{}).(string)
	return uid
}
