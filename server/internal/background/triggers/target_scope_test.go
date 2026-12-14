package triggers_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	assistantsrepo "github.com/speakeasy-api/gram/server/internal/assistants/repo"
	"github.com/speakeasy-api/gram/server/internal/background/triggers"
	orgrepo "github.com/speakeasy-api/gram/server/internal/organizations/repo"
	projectsrepo "github.com/speakeasy-api/gram/server/internal/projects/repo"
	triggerrepo "github.com/speakeasy-api/gram/server/internal/triggers/repo"
)

// createForeignAssistant seeds an assistant in another organization and
// project than the fixture's.
func (f identityFixture) createForeignAssistant(t *testing.T) uuid.UUID {
	t.Helper()
	ctx := t.Context()

	_, err := orgrepo.New(f.db).UpsertOrganizationMetadata(ctx, orgrepo.UpsertOrganizationMetadataParams{ID: "org-globex", Name: "Globex", Slug: "globex", WorkosID: pgtype.Text{}, Whitelisted: pgtype.Bool{}, CreationSource: pgtype.Text{}})
	require.NoError(t, err)
	project, err := projectsrepo.New(f.db).CreateProject(ctx, projectsrepo.CreateProjectParams{Name: "Globex", Slug: "globex", OrganizationID: "org-globex"})
	require.NoError(t, err)
	assistant, err := assistantsrepo.New(f.db).CreateAssistant(ctx, assistantsrepo.CreateAssistantParams{ProjectID: project.ID, OrganizationID: "org-globex", CreatedByUserID: pgtype.Text{}, Name: "Globex assistant", Model: "openai/gpt-4o-mini", Instructions: "", WarmTtlSeconds: 300, MaxConcurrency: 1, Status: "active"})
	require.NoError(t, err)
	return assistant.ID
}

func TestAppCreateRejectsAssistantOutsideProject(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)

	params := f.createParams()
	params.TargetRef = f.createForeignAssistant(t).String()
	_, err := f.app.Create(t.Context(), params)
	require.ErrorIs(t, err, triggers.ErrBadRequest)
	require.ErrorContains(t, err, "target assistant not found in this project")

	params.TargetRef = "not-an-assistant-id"
	_, err = f.app.Create(t.Context(), params)
	require.ErrorIs(t, err, triggers.ErrBadRequest)

	items, err := f.app.ListInstances(t.Context(), f.projectID)
	require.NoError(t, err)
	require.Empty(t, items)
}

func TestAppUpdateRejectsRetargetOutsideProject(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)

	item, err := f.app.Create(t.Context(), f.createParams())
	require.NoError(t, err)

	foreign := f.createForeignAssistant(t)
	_, err = f.app.Update(t.Context(), triggers.UpdateParams{ID: item.ID, OrganizationID: item.OrganizationID, ProjectID: f.projectID, DefinitionSlug: item.DefinitionSlug, Name: item.Name, EnvironmentID: item.EnvironmentID, AuthClientID: item.AuthClientID, TargetKind: item.TargetKind, TargetRef: foreign.String(), TargetDisplay: item.TargetDisplay, Config: map[string]any{}, Status: item.Status})
	require.ErrorIs(t, err, triggers.ErrBadRequest)

	stored, err := f.app.GetInstance(t.Context(), f.projectID, item.ID)
	require.NoError(t, err)
	require.Equal(t, f.assistantID.String(), stored.TargetRef)
}

func TestAppStoresCanonicalAssistantTargetRef(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	padded := " " + strings.ToUpper(f.assistantID.String()) + " "

	params := f.createParams()
	params.TargetRef = padded
	item, err := f.app.Create(t.Context(), params)
	require.NoError(t, err)
	require.Equal(t, f.assistantID.String(), item.TargetRef)

	updated, err := f.app.Update(t.Context(), triggers.UpdateParams{ID: item.ID, OrganizationID: item.OrganizationID, ProjectID: f.projectID, DefinitionSlug: item.DefinitionSlug, Name: item.Name, EnvironmentID: item.EnvironmentID, AuthClientID: item.AuthClientID, TargetKind: item.TargetKind, TargetRef: padded, TargetDisplay: item.TargetDisplay, Config: map[string]any{}, Status: item.Status})
	require.NoError(t, err)
	require.Equal(t, f.assistantID.String(), updated.TargetRef)
}

// seedRawTrigger stores a trigger row directly, the way rows written before
// target checks existed could look.
func (f identityFixture) seedRawTrigger(t *testing.T, targetRef string, status string) triggerrepo.TriggerInstance {
	t.Helper()
	item, err := triggerrepo.New(f.db).CreateTriggerInstance(t.Context(), triggerrepo.CreateTriggerInstanceParams{OrganizationID: "org-trigger-test", ProjectID: f.projectID, DefinitionSlug: triggers.DefinitionSlugGithub, Name: "Legacy trigger", EnvironmentID: uuid.NullUUID{UUID: f.environmentID, Valid: true}, AuthClientID: uuid.NullUUID{}, TargetKind: triggers.TargetKindAssistant, TargetRef: targetRef, TargetDisplay: "Legacy", ConfigJson: []byte(`{}`), Status: status})
	require.NoError(t, err)
	return item
}

func TestAppUpdateKeepsLegacySpellingOfSameAssistant(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	legacyRef := strings.ToUpper(f.assistantID.String())
	item := f.seedRawTrigger(t, legacyRef, triggers.StatusActive)

	updated, err := f.app.Update(t.Context(), triggers.UpdateParams{ID: item.ID, OrganizationID: item.OrganizationID, ProjectID: f.projectID, DefinitionSlug: item.DefinitionSlug, Name: "Renamed", EnvironmentID: item.EnvironmentID, AuthClientID: item.AuthClientID, TargetKind: item.TargetKind, TargetRef: f.assistantID.String(), TargetDisplay: item.TargetDisplay, Config: map[string]any{}, Status: item.Status})
	require.NoError(t, err)
	require.Equal(t, legacyRef, updated.TargetRef)
	require.Equal(t, "Renamed", updated.Name)
}

func TestAppRejectsZeroAssistantTarget(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)

	params := f.createParams()
	params.TargetRef = uuid.Nil.String()
	_, err := f.app.Create(t.Context(), params)
	require.ErrorIs(t, err, triggers.ErrBadRequest)
}

func TestAppResumeRejectsTargetOutsideProject(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	item := f.seedRawTrigger(t, f.createForeignAssistant(t).String(), triggers.StatusPaused)

	_, err := f.app.SetStatus(t.Context(), f.projectID, item.ID, triggers.StatusActive)
	require.ErrorIs(t, err, triggers.ErrBadRequest)

	stored, err := f.app.GetInstance(t.Context(), f.projectID, item.ID)
	require.NoError(t, err)
	require.Equal(t, triggers.StatusPaused, stored.Status)

	paused, err := f.app.SetStatus(t.Context(), f.projectID, item.ID, triggers.StatusPaused)
	require.NoError(t, err)
	require.Equal(t, triggers.StatusPaused, paused.Status)
}

func TestAppUpdateRepairsUnparseableLegacyTargetRef(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	canonical := f.assistantID.String()
	item := f.seedRawTrigger(t, "  "+canonical+"  ", triggers.StatusActive)

	updated, err := f.app.Update(t.Context(), triggers.UpdateParams{ID: item.ID, OrganizationID: item.OrganizationID, ProjectID: f.projectID, DefinitionSlug: item.DefinitionSlug, Name: item.Name, EnvironmentID: item.EnvironmentID, AuthClientID: item.AuthClientID, TargetKind: item.TargetKind, TargetRef: canonical, TargetDisplay: item.TargetDisplay, Config: map[string]any{}, Status: item.Status})
	require.NoError(t, err)
	require.Equal(t, canonical, updated.TargetRef)
}

func TestSameTarget(t *testing.T) {
	t.Parallel()

	idA := uuid.New()
	idB := uuid.New()

	for _, tc := range []struct {
		name       string
		storedKind string
		storedRef  string
		nextKind   string
		nextRef    string
		want       bool
	}{
		{
			name:       "assistant canonical exact match",
			storedKind: triggers.TargetKindAssistant,
			storedRef:  idA.String(),
			nextKind:   triggers.TargetKindAssistant,
			nextRef:    idA.String(),
			want:       true,
		},
		{
			name:       "assistant uppercase and padded incoming spelling match",
			storedKind: triggers.TargetKindAssistant,
			storedRef:  idA.String(),
			nextKind:   triggers.TargetKindAssistant,
			nextRef:    " " + strings.ToUpper(idA.String()) + " ",
			want:       true,
		},
		{
			name:       "assistant legacy uppercase stored matches canonical",
			storedKind: triggers.TargetKindAssistant,
			storedRef:  strings.ToUpper(idA.String()),
			nextKind:   triggers.TargetKindAssistant,
			nextRef:    idA.String(),
			want:       true,
		},
		{
			name:       "assistant different uuids do not match",
			storedKind: triggers.TargetKindAssistant,
			storedRef:  idA.String(),
			nextKind:   triggers.TargetKindAssistant,
			nextRef:    idB.String(),
			want:       false,
		},
		{
			name:       "assistant unparseable stored ref does not match canonical",
			storedKind: triggers.TargetKindAssistant,
			storedRef:  "  " + idA.String() + "  ",
			nextKind:   triggers.TargetKindAssistant,
			nextRef:    idA.String(),
			want:       false,
		},
		{
			name:       "non-assistant exact match",
			storedKind: triggers.TargetKindNoop,
			storedRef:  "sink-a",
			nextKind:   triggers.TargetKindNoop,
			nextRef:    "sink-a",
			want:       true,
		},
		{
			name:       "non-assistant case difference does not match",
			storedKind: triggers.TargetKindNoop,
			storedRef:  "sink-a",
			nextKind:   triggers.TargetKindNoop,
			nextRef:    "SINK-A",
			want:       false,
		},
		{
			name:       "different target kinds do not match",
			storedKind: triggers.TargetKindAssistant,
			storedRef:  idA.String(),
			nextKind:   triggers.TargetKindNoop,
			nextRef:    idA.String(),
			want:       false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, triggers.SameTarget(tc.storedKind, tc.storedRef, tc.nextKind, tc.nextRef))
		})
	}
}
