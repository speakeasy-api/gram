package audit

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/speakeasy-api/gram/server/internal/audit/repo"
	"github.com/speakeasy-api/gram/server/internal/conv"
	"github.com/speakeasy-api/gram/server/internal/urn"
)

const (
	ActionPluginRepositoryBind        Action = "plugin-repository:bind"
	ActionPluginRepositoryReprovision Action = "plugin-repository:reprovision"
	ActionPluginRepositoryReplace     Action = "plugin-repository:replace"

	subjectTypePluginRepository subjectType = "plugin_repository"
)

type LogPluginRepositoryBindingEvent struct {
	OrganizationID   string
	ProjectID        uuid.UUID
	Actor            urn.Principal
	ActorDisplayName *string
	RepositoryID     string //nolint:glint // auditeventurnnaming: GitHub identifier kept as metadata, not an audit subject.
	InstallationID   string //nolint:glint // auditeventurnnaming: GitHub identifier kept as metadata, not an audit subject.
	RepositoryOwner  string
	RepositoryName   string
	Evidence         string
	Reprovisioned    bool
	// Previous is the binding this change retired or relocated. Nil when the
	// project was unbound.
	Previous *PluginRepositoryBindingLocation
}

// PluginRepositoryBindingLocation is a repository binding as recorded before
// a staff replacement.
type PluginRepositoryBindingLocation struct {
	RepositoryID    string
	InstallationID  string
	RepositoryOwner string
	RepositoryName  string
}

type pluginRepositoryBindingPrevious struct {
	RepositoryID    string `json:"repository_id"`
	InstallationID  string `json:"installation_id"`
	RepositoryOwner string `json:"repo_owner"`
	RepositoryName  string `json:"repo_name"`
}

// LogPluginRepositoryBinding records the staff decision alongside the binding.
// Historical evidence and recovery reasons are internal and have no webhook.
// A change with a Previous binding is recorded as a replacement.
func (l *Logger) LogPluginRepositoryBinding(ctx context.Context, dbtx repo.DBTX, event LogPluginRepositoryBindingEvent) error {
	action := ActionPluginRepositoryBind
	switch {
	case event.Previous != nil:
		action = ActionPluginRepositoryReplace
	case event.Reprovisioned:
		action = ActionPluginRepositoryReprovision
	}
	var previous *pluginRepositoryBindingPrevious
	if event.Previous != nil {
		previous = &pluginRepositoryBindingPrevious{
			RepositoryID:    event.Previous.RepositoryID,
			InstallationID:  event.Previous.InstallationID,
			RepositoryOwner: event.Previous.RepositoryOwner,
			RepositoryName:  event.Previous.RepositoryName,
		}
	}
	metadata, err := marshalAuditPayload(struct {
		RepositoryID    string                           `json:"repository_id"`
		InstallationID  string                           `json:"installation_id"`
		RepositoryOwner string                           `json:"repo_owner"`
		RepositoryName  string                           `json:"repo_name"`
		Evidence        string                           `json:"evidence"`
		Provisioned     bool                             `json:"provisioned"`
		Previous        *pluginRepositoryBindingPrevious `json:"previous,omitempty"`
	}{
		RepositoryID:    event.RepositoryID,
		InstallationID:  event.InstallationID,
		RepositoryOwner: event.RepositoryOwner,
		RepositoryName:  event.RepositoryName,
		Evidence:        event.Evidence,
		Provisioned:     event.Reprovisioned,
		Previous:        previous,
	})
	if err != nil {
		return fmt.Errorf("marshal plugin repository binding audit: %w", err)
	}
	absent := conv.ToPGTextEmpty("")
	return l.log(ctx, dbtx, auditEntry{Params: repo.InsertAuditLogParams{
		IsInternal:         true,
		OrganizationID:     event.OrganizationID,
		ProjectID:          uuid.NullUUID{UUID: event.ProjectID, Valid: true},
		ActorID:            event.Actor.ID,
		ActorType:          string(event.Actor.Type),
		ActorDisplayName:   conv.PtrToPGTextEmpty(event.ActorDisplayName),
		Action:             string(action),
		SubjectID:          event.ProjectID.String(),
		SubjectType:        string(subjectTypePluginRepository),
		Metadata:           metadata,
		ActorSlug:          absent,
		SubjectDisplayName: absent,
		SubjectSlug:        absent,
		BeforeSnapshot:     nil,
		AfterSnapshot:      nil,
		ActingSurface:      absent,
		ActingClientID:     absent,
	}, OutboxEvent: nil})
}
