package contextvalues

import (
	"context"

	"github.com/google/uuid"
)

// WithCredentialProject records the project that the request credential is
// bound to (a project-bound API key, a chat session token or a principal
// credential). Only credential admission code may call it. Routes that do not
// select a project through the project-slug security scheme use
// CredentialProject to limit their results to this project.
func WithCredentialProject(ctx context.Context, projectID uuid.UUID) context.Context {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil || projectID == uuid.Nil {
		return ctx
	}
	bound := *authCtx
	bound.credentialProject = projectID
	return SetAuthContext(ctx, &bound)
}

// CredentialProject returns the project that the request credential is bound
// to. It returns false for credentials that are not bound to one project, such
// as dashboard sessions and organization-wide API keys.
func CredentialProject(ctx context.Context) (uuid.UUID, bool) {
	authCtx, ok := GetAuthContext(ctx)
	if !ok || authCtx == nil || authCtx.credentialProject == uuid.Nil {
		return uuid.Nil, false
	}
	return authCtx.credentialProject, true
}
