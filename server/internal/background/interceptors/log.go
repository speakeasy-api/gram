package interceptors

import (
	"context"
	"errors"
	"slices"

	"github.com/speakeasy-api/gram/server/internal/o11y"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	sdklog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

type Logging struct {
	interceptor.WorkerInterceptorBase
	// ExpectedRejections lists Temporal application error types that mean an
	// activity was refused for a reason only a tenant can fix. They log at Warn,
	// not as failures, because the workflow handles them as rejections.
	ExpectedRejections []string
}

func (l *Logging) InterceptWorkflow(ctx workflow.Context, next interceptor.WorkflowInboundInterceptor) interceptor.WorkflowInboundInterceptor {
	return &workflowLogExecution{
		WorkflowInboundInterceptorBase: interceptor.WorkflowInboundInterceptorBase{Next: next},
	}
}

func (l *Logging) InterceptActivity(
	ctx context.Context,
	next interceptor.ActivityInboundInterceptor,
) interceptor.ActivityInboundInterceptor {
	return &activityLogExecution{
		ActivityInboundInterceptorBase: interceptor.ActivityInboundInterceptorBase{Next: next},
		expectedRejections:             l.ExpectedRejections,
	}
}

type workflowLogExecution struct {
	interceptor.WorkflowInboundInterceptorBase
}

func (w *workflowLogExecution) ExecuteWorkflow(ctx workflow.Context, in *interceptor.ExecuteWorkflowInput) (any, error) {
	info := o11y.PullWorkflowExecutionInfo(ctx)
	if info == nil {
		return w.Next.ExecuteWorkflow(ctx, in)
	}

	logger := workflow.GetLogger(ctx)

	logger.Debug("workflow started")

	result, err := w.Next.ExecuteWorkflow(ctx, in)
	logWorkflowResult(logger, err)

	return result, err
}

type activityLogExecution struct {
	interceptor.ActivityInboundInterceptorBase
	expectedRejections []string
}

func (a *activityLogExecution) ExecuteActivity(ctx context.Context, in *interceptor.ExecuteActivityInput) (any, error) {
	info := o11y.PullActivityExecutionInfo(ctx)
	if info == nil {
		return a.Next.ExecuteActivity(ctx, in)
	}

	logger := activity.GetLogger(ctx)

	logger.Debug("activity started")

	result, err := a.Next.ExecuteActivity(ctx, in)
	logActivityResult(logger, err, a.expectedRejections)

	return result, err
}

// logWorkflowResult downgrades benign Temporal sentinels (ContinueAsNew,
// Canceled) to Info so they stay out of failure alerts and log noise.
func logWorkflowResult(logger sdklog.Logger, err error) {
	switch {
	case err == nil:
		logger.Info("workflow finished")
	case workflow.IsContinueAsNewError(err):
		logger.Info("workflow continuing as new")
	case temporal.IsCanceledError(err):
		logger.Info("workflow canceled")
	default:
		logger.Error("workflow failed", "error", err.Error())
	}
}

// logActivityResult downgrades the Canceled sentinel (worker shutdown,
// workflow timeout, caller cancel) to Info and expected rejections to Warn so
// they stay out of failure alerts.
func logActivityResult(logger sdklog.Logger, err error, expectedRejections []string) {
	var appErr *temporal.ApplicationError
	switch {
	case err == nil:
		logger.Info("activity finished")
	case temporal.IsCanceledError(err):
		logger.Info("activity canceled")
	case errors.As(err, &appErr) && slices.Contains(expectedRejections, appErr.Type()):
		logger.Warn("activity rejected", "error", err.Error())
	default:
		logger.Error("activity failed", "error", err.Error())
	}
}
