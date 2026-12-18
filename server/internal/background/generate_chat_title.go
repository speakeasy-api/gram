package background

import (
	"context"
	"fmt"
	"time"

	"github.com/speakeasy-api/gram/server/internal/background/activities"
	tenv "github.com/speakeasy-api/gram/server/internal/temporal"
	"go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

type GenerateChatTitleParams struct {
	ChatID    string
	OrgID     string
	ProjectID string
}

// chatTitleStartTimeout bounds the workflow start. Callers schedule from
// request paths, and without a deadline the SDK retries a degraded frontend
// for a minute.
const chatTitleStartTimeout = 2 * time.Second

const (
	// chatTitleActivityTimeout bounds one attempt: loading the chat's latest
	// generation and one LLM call. Very large chats can take tens of seconds
	// to read while the database is busy, and nobody waits on a title, so the
	// budget is generous rather than tight.
	chatTitleActivityTimeout = 2 * time.Minute

	// chatTitleMaxAttempts is how many times the activity runs before the
	// chat keeps its current title.
	chatTitleMaxAttempts = 3

	// chatTitleRetryInterval is the wait before the first retry; it doubles
	// for the next one.
	chatTitleRetryInterval = 5 * time.Second

	// chatTitleRunTimeout bounds the whole run: every attempt at its full
	// timeout plus both retry waits (5 s and 10 s), rounded up.
	chatTitleRunTimeout = chatTitleMaxAttempts*chatTitleActivityTimeout + time.Minute
)

// TemporalChatTitleGenerator starts the title workflow. Each caller declares
// the ChatTitleGenerator interface it consumes.
type TemporalChatTitleGenerator struct {
	TemporalEnv *tenv.Environment
}

func (t *TemporalChatTitleGenerator) ScheduleChatTitleGeneration(ctx context.Context, chatID, orgID, projectID string) error {
	ctx, cancel := context.WithTimeout(ctx, chatTitleStartTimeout)
	defer cancel()
	_, err := ExecuteGenerateChatTitleWorkflow(ctx, t.TemporalEnv, GenerateChatTitleParams{
		ChatID:    chatID,
		OrgID:     orgID,
		ProjectID: projectID,
	})
	return err
}

func ExecuteGenerateChatTitleWorkflow(ctx context.Context, env *tenv.Environment, params GenerateChatTitleParams) (client.WorkflowRun, error) {
	if env == nil {
		return nil, tenv.ErrNotConfigured
	}
	id := fmt.Sprintf("v1:generate-chat-title:%s", params.ChatID)
	return env.Client().ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                    id,
		TaskQueue:             string(env.Queue()),
		WorkflowIDReusePolicy: enums.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
		WorkflowRunTimeout:    chatTitleRunTimeout,
	}, GenerateChatTitleWorkflow, params)
}

func GenerateChatTitleWorkflow(ctx workflow.Context, params GenerateChatTitleParams) error {
	ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: chatTitleActivityTimeout,
		RetryPolicy: &temporal.RetryPolicy{
			MaximumAttempts:    chatTitleMaxAttempts,
			InitialInterval:    chatTitleRetryInterval,
			BackoffCoefficient: 2.0,
			MaximumInterval:    30 * time.Second,
		},
	})

	var a *Activities
	err := workflow.ExecuteActivity(
		ctx,
		a.GenerateChatTitle,
		activities.GenerateChatTitleArgs{
			ChatID:    params.ChatID,
			OrgID:     params.OrgID,
			ProjectID: params.ProjectID,
		},
	).Get(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to generate chat title: %w", err)
	}
	return nil
}
