package skills_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/skills"
	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/authz"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/skills"
)

// nextVersionPayload names the next version of a skill for recordNextVersion.
type nextVersionPayload struct {
	ID      string
	Content string
	// Files nil keeps the current version's files; empty removes them.
	Files []*types.SkillFileInput

	SessionToken     *string
	ApikeyToken      *string
	ProjectSlugInput *string
}

// recordNextVersion records the next version of an existing skill the only way the
// service allows: it proposes the content as a change request and merges it.
func recordNextVersion(ctx context.Context, service *skills.Service, payload *nextVersionPayload) (*gen.RecordSkillResult, error) {
	proposed, err := service.CreateChangeRequest(ctx, &gen.CreateChangeRequestPayload{
		ID: payload.ID, Title: "Test change", Description: nil, Content: payload.Content, Files: payload.Files, BaseVersionID: nil,
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("propose version: %w", err)
	}
	merged, err := service.MergeChangeRequest(ctx, &gen.MergeChangeRequestPayload{
		ID: payload.ID, ChangeRequestID: proposed.ID, Revision: proposed.Revision, SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	if err != nil {
		return nil, fmt.Errorf("merge version: %w", err)
	}
	return &gen.RecordSkillResult{Skill: merged.Skill, Version: merged.Version, CreatedSkill: false, CreatedVersion: true}, nil
}

func scriptFile(path, content string) *types.SkillFileInput {
	return &types.SkillFileInput{Path: path, Content: []byte(content), ContentType: nil}
}

// reviewerContext acts as a second user of the project holding scopes.
func reviewerContext(t *testing.T, ctx context.Context, ti *testInstance, scopes ...authz.Scope) context.Context {
	t.Helper()

	authContext := *ti.authContext
	authContext.UserID = "reviewer-" + uuid.NewString()[:8]
	reviewerCtx := contextvalues.SetAuthContext(ctx, &authContext)
	grants := make([]authz.Grant, len(scopes))
	for i, scope := range scopes {
		grants[i] = authz.NewGrant(scope, ti.projectID.String())
	}
	return authztest.WithExactGrants(t, reviewerCtx, grants...)
}

func createScriptSkill(t *testing.T, ctx context.Context, ti *testInstance, name, script string) *gen.RecordSkillResult {
	t.Helper()

	result, err := ti.service.Create(ctx, &gen.CreatePayload{
		Content: skillManifest(name, "Runs a script.", "Run scripts/run.sh."),
		Files: []*types.SkillFileInput{
			scriptFile("scripts/run.sh", script),
			scriptFile("references/REFERENCE.md", "# Reference\n"),
		},
		SessionToken: nil, ApikeyToken: nil, ProjectSlugInput: nil,
	})
	require.NoError(t, err)
	return result
}
