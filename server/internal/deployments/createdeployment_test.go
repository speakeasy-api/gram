package deployments_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	goahttp "goa.design/goa/v3/http"
	"golang.org/x/sync/errgroup"

	agen "github.com/speakeasy-api/gram/server/gen/assets"
	gen "github.com/speakeasy-api/gram/server/gen/deployments"
	deploymentshttp "github.com/speakeasy-api/gram/server/gen/http/deployments/server"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/audit"
	"github.com/speakeasy-api/gram/server/internal/audit/audittest"
	"github.com/speakeasy-api/gram/server/internal/authztest"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	deprepo "github.com/speakeasy-api/gram/server/internal/deployments/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

func TestDeploymentsService_CreateDeployment(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)

	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))

	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-random-idempotency-key",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "test-doc",
				Slug:    "test-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create deployment")

	require.NotEqual(t, uuid.Nil.String(), dep.Deployment.ID, "deployment ID is nil")
	require.Equal(t, "completed", dep.Deployment.Status, "deployment status is not completed")

	repo := testrepo.New(ti.conn)
	tools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(dep.Deployment.ID))
	require.NoError(t, err, "list deployment tools")
	require.Len(t, tools, 5, "expected 5 tools")

	t.Run("tool names", func(t *testing.T) {
		t.Parallel()

		names := lo.Map(tools, func(t testrepo.HttpToolDefinition, _ int) string {
			return t.Name
		})
		require.ElementsMatch(t, names, []string{
			"test_doc_get_todos",
			"test_doc_create_todo",
			"test_doc_get_todo_by_id",
			"test_doc_update_todo",
			"test_doc_delete_todo",
		}, "mismatched tool names")
	})

	t.Run("tool attributes", func(t *testing.T) {
		t.Parallel()

		name := "test_doc_get_todo_by_id"

		tool, ok := lo.Find(tools, func(t testrepo.HttpToolDefinition) bool {
			return t.Name == name
		})

		require.True(t, ok, "tool %s not found", name)
		require.Equal(t, "Get a todo by ID", tool.Summary)
		require.Equal(t, "Retrieve a specific todo item by its ID", tool.Description)
		require.Equal(t, "getTodoById", tool.Openapiv3Operation.String)
		require.Equal(t, "GET", tool.HttpMethod)
		require.Equal(t, "/todos/{id}", tool.Path)
		require.JSONEq(t, `{"type": "object", "required": ["pathParameters"], "properties": {"pathParameters": {"type": "object", "required": ["id"], "properties": {"id": {"type": "string", "format": "uuid", "description": "The ID of the todo to retrieve"}}, "additionalProperties": false}}, "additionalProperties": false}`, string(tool.Schema))
		require.JSONEq(t, `[{"ApiKeyAuth": []}, {"BearerAuth": []}]`, string(tool.Security))
		require.Empty(t, tool.Tags, "tags are not empty")
	})
}

func TestDeploymentsService_CreateDeployment_PersistsOperationTags(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)

	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-with-tags.yaml"))

	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-tagged-deployment",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "test-doc",
				Slug:    "test-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create deployment")
	require.Equal(t, "completed", dep.Deployment.Status, "deployment status is not completed")

	repo := testrepo.New(ti.conn)
	tools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(dep.Deployment.ID))
	require.NoError(t, err, "list deployment tools")
	require.Len(t, tools, 3, "expected 3 tools")

	tagsByName := make(map[string][]string, len(tools))
	for _, tool := range tools {
		tagsByName[tool.Name] = tool.Tags
	}

	// Operation with multiple tags persists every tag in source order.
	require.Equal(t, []string{"todos", "admin"}, tagsByName["test_doc_get_todos"],
		"multi-tagged operation should persist both tags in source order")

	// Operation with a single tag persists that one tag.
	require.Equal(t, []string{"todos"}, tagsByName["test_doc_get_todo_by_id"],
		"single-tagged operation should persist its one tag")

	// Operation without tags must remain untagged even though the document
	// declares root-level tag metadata. The column is NOT NULL, so the value
	// should be an empty slice, not nil.
	require.NotNil(t, tagsByName["test_doc_delete_todo"],
		"untagged operation should receive a non-nil empty slice (the column is NOT NULL)")
	require.Empty(t, tagsByName["test_doc_delete_todo"],
		"root-level document tags must not propagate onto an operation that declares no tags")
}

func TestDeploymentsService_CreateDeployment_NonBlocking(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)

	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-non-blocking-deployment",
		NonBlocking:    new(true),
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "test-doc",
				Slug:    "test-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create deployment in non-blocking mode")
	require.NotEqual(t, uuid.Nil.String(), dep.Deployment.ID, "deployment ID is nil")
	// Non-blocking returns immediately but the workflow runs concurrently, so
	// the status may be "created", "pending", or "completed" depending on timing.
	require.Contains(t, []string{"created", "pending", "completed"}, dep.Deployment.Status,
		"deployment status should be a valid early state")
	require.Len(t, dep.Deployment.Openapiv3Assets, 1, "expected 1 openapi asset")
	require.Equal(t, "test-doc", dep.Deployment.Openapiv3Assets[0].Name, "unexpected asset name")

	// Poll until the non-blocking deployment completes
	var finalStatus string
	require.Eventually(t, func() bool {
		result, err := ti.service.GetDeployment(ctx, &gen.GetDeploymentPayload{
			ID:               dep.Deployment.ID,
			ApikeyToken:      nil,
			SessionToken:     nil,
			ProjectSlugInput: nil,
		})
		if err != nil {
			return false
		}
		finalStatus = result.Status
		return finalStatus == "completed" || finalStatus == "failed"
	}, 10*time.Second, 100*time.Millisecond, "non-blocking deployment should eventually complete")

	require.Equal(t, "completed", finalStatus, "non-blocking deployment should complete successfully")
}

func TestDeploymentsService_CreateDeployment_Idempotency(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)

	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	var idmap sync.Map
	var eg errgroup.Group

	for range 5 {
		eg.Go(func() error {
			dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
				ApikeyToken:      nil,
				SessionToken:     nil,
				ProjectSlugInput: nil,
				IdempotencyKey:   "idempotency-key",
				GithubRepo:       nil,
				GithubPr:         nil,
				GithubSha:        nil,
				ExternalID:       nil,
				ExternalURL:      nil,
				Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
					{
						AssetID: ares.Asset.ID,
						Name:    "test-doc",
						Slug:    "test-doc",
					},
				},
				Functions: []*gen.AddFunctionsForm{},
			})
			if err != nil {
				return fmt.Errorf("create deployment: %w", err)
			}

			idmap.Store(dep.Deployment.ID, struct{}{})

			return nil
		})
	}

	require.NoError(t, eg.Wait(), "create deployments concurrently")

	createdIDs := []string{}

	idmap.Range(func(key, value any) bool {
		k, ok := key.(string)
		require.True(t, ok, "key is not a string")

		createdIDs = append(createdIDs, k)

		return true
	})

	require.Len(t, createdIDs, 1, "expected 1 deployment")

	repo := testrepo.New(ti.conn)
	tools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(createdIDs[0]))
	require.NoError(t, err, "list deployment tools")
	require.Len(t, tools, 5, "expected 5 tools")
	names := lo.Map(tools, func(t testrepo.HttpToolDefinition, _ int) string {
		return t.Name
	})
	require.ElementsMatch(t, names, []string{
		"test_doc_get_todos",
		"test_doc_create_todo",
		"test_doc_get_todo_by_id",
		"test_doc_update_todo",
		"test_doc_delete_todo",
	}, "mismatched tool names")
}

func TestDeploymentsService_CreateDeployment_MultipleDocuments(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)

	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Upload petstore document
	petstoreBS := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	petstoreRes, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(petstoreBS.Len()),
	}, io.NopCloser(petstoreBS))
	require.NoError(t, err, "upload petstore openapi v3 asset")

	// Upload todo document
	todoBS := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	todoRes, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(todoBS.Len()),
	}, io.NopCloser(todoBS))
	require.NoError(t, err, "upload todo openapi v3 asset")

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-multiple-docs",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: petstoreRes.Asset.ID,
				Name:    "petstore-api",
				Slug:    "petstore-api",
			},
			{
				AssetID: todoRes.Asset.ID,
				Name:    "todo-api",
				Slug:    "todo-api",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create deployment")

	require.NotEqual(t, uuid.Nil.String(), dep.Deployment.ID, "deployment ID is nil")
	require.Equal(t, "completed", dep.Deployment.Status, "deployment status is not completed")

	repo := testrepo.New(ti.conn)
	tools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(dep.Deployment.ID))
	require.NoError(t, err, "list deployment tools")
	require.Len(t, tools, 9, "expected 9 tools (4 from petstore + 5 from todo)")

	t.Run("tool names from both documents", func(t *testing.T) {
		t.Parallel()

		names := lo.Map(tools, func(t testrepo.HttpToolDefinition, _ int) string {
			return t.Name
		})
		require.ElementsMatch(t, names, []string{
			// Petstore tools
			"petstore_api_list_pets",
			"petstore_api_create_pets",
			"petstore_api_show_pet_by_id",
			"petstore_api_delete_pet",
			// Todo tools
			"todo_api_get_todos",
			"todo_api_create_todo",
			"todo_api_get_todo_by_id",
			"todo_api_update_todo",
			"todo_api_delete_todo",
		}, "mismatched tool names")
	})

	t.Run("verify petstore tool attributes", func(t *testing.T) {
		t.Parallel()

		name := "petstore_api_show_pet_by_id"

		tool, ok := lo.Find(tools, func(t testrepo.HttpToolDefinition) bool {
			return t.Name == name
		})

		require.True(t, ok, "tool %s not found", name)
		require.Equal(t, "Info for a specific pet", tool.Summary)
		require.Equal(t, "showPetById", tool.Openapiv3Operation.String)
		require.Equal(t, "GET", tool.HttpMethod)
		require.Equal(t, "/pets/{petId}", tool.Path)
	})

	t.Run("verify todo tool attributes", func(t *testing.T) {
		t.Parallel()

		name := "todo_api_get_todo_by_id"

		tool, ok := lo.Find(tools, func(t testrepo.HttpToolDefinition) bool {
			return t.Name == name
		})

		require.True(t, ok, "tool %s not found", name)
		require.Equal(t, "Get a todo by ID", tool.Summary)
		require.Equal(t, "Retrieve a specific todo item by its ID", tool.Description)
		require.Equal(t, "getTodoById", tool.Openapiv3Operation.String)
		require.Equal(t, "GET", tool.HttpMethod)
		require.Equal(t, "/todos/{id}", tool.Path)
	})
}

func TestDeploymentsService_CreateDeployment_AuditLog(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsCreate)
	require.NoError(t, err)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err, "upload openapi v3 asset")

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-audit-create-deployment",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: ares.Asset.ID,
				Name:    "audit-doc",
				Slug:    "audit-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err)
	require.NotNil(t, dep)

	record, err := audittest.LatestAuditLogByAction(ctx, ti.conn, audit.ActionDeploymentsCreate)
	require.NoError(t, err)
	require.Equal(t, string(audit.ActionDeploymentsCreate), record.Action)
	require.Equal(t, "deployment", record.SubjectType)
	require.Empty(t, record.SubjectDisplay)
	require.Empty(t, record.SubjectSlug)
	require.Nil(t, record.Metadata)
	require.Nil(t, record.BeforeSnapshot)
	require.Nil(t, record.AfterSnapshot)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount+1, afterCount)
}

func TestDeploymentsService_CreateDeployment_AuditLog_NotWrittenOnFailure(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	beforeCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsCreate)
	require.NoError(t, err)

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-audit-create-deployment-failure",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: "invalid-uuid",
				Name:    "audit-doc",
				Slug:    "audit-doc",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.Error(t, err)
	require.Nil(t, dep)

	afterCount, err := audittest.AuditLogCountByAction(ctx, ti.conn, audit.ActionDeploymentsCreate)
	require.NoError(t, err)
	require.Equal(t, beforeCount, afterCount)
}

func TestDeploymentsService_CreateDeployment_InvalidDocument(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)

	ctx, ti := newTestDeploymentService(t, assetStorage)

	// Upload petstore document
	petstoreBS := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/petstore-valid.yaml"))
	petstoreRes, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(petstoreBS.Len()),
	}, io.NopCloser(petstoreBS))
	require.NoError(t, err, "upload petstore openapi v3 asset")

	// Upload invalid document
	invalidBS := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/invalid.yaml"))
	invalidRes, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(invalidBS.Len()),
	}, io.NopCloser(invalidBS))
	require.NoError(t, err, "upload todo openapi v3 asset")

	dep, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
		IdempotencyKey: "test-multiple-docs-one-invalid",
		Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
			{
				AssetID: petstoreRes.Asset.ID,
				Name:    "petstore-api",
				Slug:    "petstore-api",
			},
			{
				AssetID: invalidRes.Asset.ID,
				Name:    "invalid-api",
				Slug:    "invalid-api",
			},
		},
		Functions:        []*gen.AddFunctionsForm{},
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		GithubRepo:       nil,
		GithubPr:         nil,
		GithubSha:        nil,
		ExternalID:       nil,
		ExternalURL:      nil,
	})
	require.NoError(t, err, "create deployment")

	require.NotEqual(t, uuid.Nil.String(), dep.Deployment.ID, "deployment ID is nil")
	require.Equal(t, "completed", dep.Deployment.Status, "deployment should still complete even if it contains invalid documents")

	repo := testrepo.New(ti.conn)
	tools, err := repo.ListDeploymentHTTPTools(ctx, uuid.MustParse(dep.Deployment.ID))
	require.NoError(t, err, "list deployment tools failed")
	require.Len(t, tools, 4, "expected 4 tools (4 from petstore + 0 from invalid)")
}

func TestCreateDeployment_CreateDeployment_Validation(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	t.Run("no assets", func(t *testing.T) {
		t.Parallel()

		_, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
			IdempotencyKey:   "test-key",
			Openapiv3Assets:  []*gen.AddOpenAPIv3DeploymentAssetForm{},
			Functions:        []*gen.AddFunctionsForm{},
			ApikeyToken:      nil,
			SessionToken:     nil,
			ProjectSlugInput: nil,
			GithubRepo:       nil,
			GithubPr:         nil,
			GithubSha:        nil,
			ExternalID:       nil,
			ExternalURL:      nil,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "at least one openapi document or functions file is required")
	})

	t.Run("invalid asset ID", func(t *testing.T) {
		t.Parallel()

		_, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
			IdempotencyKey: "test-key",
			Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{
				{
					AssetID: "invalid-uuid",
					Name:    "test-doc",
					Slug:    "test-doc",
				},
			},
			Functions:        []*gen.AddFunctionsForm{},
			ApikeyToken:      nil,
			SessionToken:     nil,
			ProjectSlugInput: nil,
			GithubRepo:       nil,
			GithubPr:         nil,
			GithubSha:        nil,
			ExternalID:       nil,
			ExternalURL:      nil,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "error parsing openapi asset id")
	})

}

func TestDeploymentsService_CreateDeployment_SharedKeyAcrossProjects(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctxA, ti := newTestDeploymentService(t, assetStorage)
	ctxB := authztest.InitAuthContext(t, t.Context(), ti.conn, ti.sessionManager)

	authA, ok := contextvalues.GetAuthContext(ctxA)
	require.True(t, ok)
	authB, ok := contextvalues.GetAuthContext(ctxB)
	require.True(t, ok)
	require.NotEqual(t, *authA.ProjectID, *authB.ProjectID)

	uploadTodo := func(ctx context.Context) string {
		bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
		ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
			ApikeyToken:      nil,
			SessionToken:     nil,
			ProjectSlugInput: nil,
			ContentType:      "application/x-yaml",
			ContentLength:    int64(bs.Len()),
		}, io.NopCloser(bs))
		require.NoError(t, err)
		return ares.Asset.ID
	}

	assetA := uploadTodo(ctxA)
	assetB := uploadTodo(ctxB)
	sharedKey := "refs/heads/main:abc/def"

	payloadFor := func(assetID string) *gen.CreateDeploymentPayload {
		return &gen.CreateDeploymentPayload{
			IdempotencyKey: sharedKey,
			Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{{
				AssetID: assetID,
				Name:    "test-doc",
				Slug:    "test-doc",
			}},
			Functions:        []*gen.AddFunctionsForm{},
			ApikeyToken:      nil,
			SessionToken:     nil,
			ProjectSlugInput: nil,
			GithubRepo:       nil,
			GithubPr:         nil,
			GithubSha:        nil,
			ExternalID:       nil,
			ExternalURL:      nil,
		}
	}

	depA, err := ti.service.CreateDeployment(ctxA, payloadFor(assetA))
	require.NoError(t, err)
	require.Equal(t, "completed", depA.Deployment.Status)

	depB, err := ti.service.CreateDeployment(ctxB, payloadFor(assetB))
	require.NoError(t, err)
	require.Equal(t, "completed", depB.Deployment.Status)
	require.NotEqual(t, depA.Deployment.ID, depB.Deployment.ID)

	tRepo := testrepo.New(ti.conn)
	toolsA, err := tRepo.ListDeploymentHTTPTools(ctxA, uuid.MustParse(depA.Deployment.ID))
	require.NoError(t, err)
	require.Len(t, toolsA, 5)

	toolsB, err := tRepo.ListDeploymentHTTPTools(ctxB, uuid.MustParse(depB.Deployment.ID))
	require.NoError(t, err)
	require.Len(t, toolsB, 5)

	// Querying project A by the shared key returns project A's own status even
	// after project B wrote newer status rows for the same key.
	rowA, err := deprepo.New(ti.conn).GetDeploymentByIdempotencyKey(ctxA, deprepo.GetDeploymentByIdempotencyKeyParams{
		IdempotencyKey: sharedKey,
		ProjectID:      *authA.ProjectID,
	})
	require.NoError(t, err)
	require.Equal(t, depA.Deployment.ID, rowA.Deployment.ID.String())
	require.Equal(t, "completed", rowA.Status)

	// Re-sending the same key for project A deduplicates to deployment A.
	replayA, err := ti.service.CreateDeployment(ctxA, payloadFor(assetA))
	require.NoError(t, err)
	require.Equal(t, depA.Deployment.ID, replayA.Deployment.ID)
	require.Equal(t, "completed", replayA.Deployment.Status)
}

func TestDeploymentsService_CreateDeployment_IdempotencyKeyValidation(t *testing.T) {
	t.Parallel()

	assetStorage := assetstest.NewTestBlobStore(t)
	ctx, ti := newTestDeploymentService(t, assetStorage)

	bs := bytes.NewBuffer(testenv.ReadFixture(t, "fixtures/todo-valid.yaml"))
	ares, err := ti.assets.UploadOpenAPIv3(ctx, &agen.UploadOpenAPIv3Form{
		ApikeyToken:      nil,
		SessionToken:     nil,
		ProjectSlugInput: nil,
		ContentType:      "application/x-yaml",
		ContentLength:    int64(bs.Len()),
	}, io.NopCloser(bs))
	require.NoError(t, err)

	invalidServiceCases := []struct {
		name string
		key  string
	}{
		{name: "empty", key: ""},
		{name: "newline control character", key: "deploy\nkey"},
		{name: "carriage return control character", key: "deploy\rkey"},
		{name: "nul control character", key: "deploy\x00key"},
		{name: "tab control character", key: "deploy\tkey"},
		{name: "del control character", key: "deploy\x7fkey"},
		{name: "invalid utf8", key: string([]byte{0xff, 0xfe})},
		{name: "exceeds max bytes ascii", key: strings.Repeat("a", 256)},
		{name: "exceeds max bytes multibyte utf8", key: strings.Repeat("é", 128)},
	}

	for _, tc := range invalidServiceCases {
		t.Run("service rejects "+tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := ti.service.CreateDeployment(ctx, &gen.CreateDeploymentPayload{
				IdempotencyKey: tc.key,
				Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{{
					AssetID: ares.Asset.ID,
					Name:    "test-doc",
					Slug:    "test-doc",
				}},
				Functions:        []*gen.AddFunctionsForm{},
				ApikeyToken:      nil,
				SessionToken:     nil,
				ProjectSlugInput: nil,
				GithubRepo:       nil,
				GithubPr:         nil,
				GithubSha:        nil,
				ExternalID:       nil,
				ExternalURL:      nil,
			})
			require.Error(t, err)
			var se *oops.ShareableError
			require.ErrorAs(t, err, &se)
			require.Equal(t, oops.CodeInvalid, se.Code)
		})
	}

	invalidHTTPCases := []struct {
		name string
		key  string
	}{
		{name: "missing", key: ""},
		{name: "exceeds max length", key: strings.Repeat("a", 256)},
	}

	for _, tc := range invalidHTTPCases {
		t.Run("http decoder rejects "+tc.name, func(t *testing.T) {
			t.Parallel()

			decode := deploymentshttp.DecodeCreateDeploymentRequest(goahttp.NewMuxer(), goahttp.RequestDecoder)
			req := httptest.NewRequest(http.MethodPost, "/rpc/deployments.create", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.key != "" {
				req.Header.Set("Idempotency-Key", tc.key)
			}

			_, err := decode(req)
			require.Error(t, err)
		})
	}

	validCases := []struct {
		name string
		key  string
	}{
		{name: "single char", key: "a"},
		{name: "ulid", key: "01jqq0ajmb4qh9eppz48dejr2m"},
		{name: "git ref with colon and slash", key: "refs/heads/main:abc/def"},
		{name: "colon runtime key", key: "test-nodejs:22-runtime"},
		{name: "git ref with at sign", key: "refs/heads/main@deadbeef"},
		{name: "max bytes", key: strings.Repeat("b", 255)},
	}

	for _, tc := range validCases {
		t.Run("accepts "+tc.name, func(t *testing.T) {
			t.Parallel()

			decode := deploymentshttp.DecodeCreateDeploymentRequest(goahttp.NewMuxer(), goahttp.RequestDecoder)
			req := httptest.NewRequest(http.MethodPost, "/rpc/deployments.create", strings.NewReader(`{}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", tc.key)

			decoded, err := decode(req)
			require.NoError(t, err)
			require.Equal(t, tc.key, decoded.IdempotencyKey)

			payload := &gen.CreateDeploymentPayload{
				IdempotencyKey: tc.key,
				Openapiv3Assets: []*gen.AddOpenAPIv3DeploymentAssetForm{{
					AssetID: ares.Asset.ID,
					Name:    "test-doc",
					Slug:    "test-doc",
				}},
				Functions:        []*gen.AddFunctionsForm{},
				ApikeyToken:      nil,
				SessionToken:     nil,
				ProjectSlugInput: nil,
				GithubRepo:       nil,
				GithubPr:         nil,
				GithubSha:        nil,
				ExternalID:       nil,
				ExternalURL:      nil,
			}

			dep, err := ti.service.CreateDeployment(ctx, payload)
			require.NoError(t, err)
			require.Equal(t, "completed", dep.Deployment.Status)

			replayed, err := ti.service.CreateDeployment(ctx, payload)
			require.NoError(t, err)
			require.Equal(t, dep.Deployment.ID, replayed.Deployment.ID)
			require.Equal(t, "completed", replayed.Deployment.Status)
		})
	}
}
