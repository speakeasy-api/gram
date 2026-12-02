package rag

import (
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	pgvector_go "github.com/pgvector/pgvector-go"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/types"
	"github.com/speakeasy-api/gram/server/internal/rag/repo"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

// TestSearchToolsetTools_CountsAndTagFiltersAcrossSearchPaths checks the
// search over a toolset index whose entries all belong to tools the toolset
// resolves to now. A limit below the number of matching entries is served by
// the approximate (HNSW) query; a limit above it falls back to the exact
// query. Both paths must return the right number of entries, honour any-tag
// and all-tag filters, and ignore entries of other toolsets, other toolset
// versions, and non-tool entries.
func TestSearchToolsetTools_CountsAndTagFiltersAcrossSearchPaths(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	conn, projectID, organizationID := newVectorSearchTestDatabase(t)
	queries := repo.New(conn)
	toolsetID := uuid.New()
	otherToolsetID := uuid.New()

	queryVector := make([]float32, 1536)
	queryVector[0] = 1

	insert := func(toolset uuid.UUID, version int64, entryKey string, name string, tags []string, rank int) {
		t.Helper()

		vector := make([]float32, 1536)
		vector[0] = 1 - float32(rank)*0.01
		vector[1] = float32(rank) * 0.01
		_, err := queries.InsertToolsetEmbedding(ctx, repo.InsertToolsetEmbeddingParams{
			ProjectID:      projectID,
			ToolsetID:      toolset,
			ToolsetVersion: version,
			EntryKey:       entryKey,
			EmbeddingModel: defaultEmbeddingModel,
			Embedding1536:  pgvector_go.NewVector(vector),
			Payload:        []byte(fmt.Sprintf(`{"name":%q}`, name)),
			Tags:           tags,
		})
		require.NoError(t, err)
	}

	tools := make([]*types.Tool, 0, 8)
	groupA := []string{}
	httpNames := []string{}
	functionNames := []string{}
	for i := range 6 {
		name := fmt.Sprintf("http_op_%d", i)
		urn := "tools:http:equiv:" + name
		tags := []string{"source:http"}
		if i < 3 {
			tags = append(tags, "group:a")
			groupA = append(groupA, name)
		}
		insert(toolsetID, 1, urn, name, tags, i)
		httpNames = append(httpNames, name)
		tools = append(tools, &types.Tool{HTTPToolDefinition: &types.HTTPToolDefinition{ToolUrn: urn, Name: name}})
	}
	for i := range 2 {
		name := fmt.Sprintf("function_op_%d", i)
		urn := "tools:function:equiv:" + name
		tags := []string{"source:function"}
		if i == 0 {
			tags = append(tags, "group:a")
			groupA = append(groupA, name)
		}
		insert(toolsetID, 1, urn, name, tags, 6+i)
		functionNames = append(functionNames, name)
		tools = append(tools, &types.Tool{FunctionToolDefinition: &types.FunctionToolDefinition{ToolUrn: urn, Name: name}})
	}
	allNames := slices.Concat(httpNames, functionNames)

	// Entries the search must never return: they sit closer to the query than
	// every target entry, so a missing filter would surface them first.
	insert(otherToolsetID, 1, "tools:http:equiv:other_toolset", "other_toolset", []string{"source:http", "group:a"}, 0)
	insert(toolsetID, 2, "tools:http:equiv:next_version", "next_version", []string{"source:http", "group:a"}, 0)
	insert(toolsetID, 1, "resources:equiv:resource", "resource_entry", []string{"source:http", "group:a"}, 0)

	client := &embeddingCompletionClientMock{}
	client.On("CreateEmbeddings", mock.Anything, organizationID, defaultEmbeddingModel, mock.Anything).
		Return([][]float32{queryVector}, nil)

	store := NewToolsetVectorStore(
		testenv.NewLogger(t),
		testenv.NewTracerProvider(t),
		conn,
		client,
	)
	toolset := types.Toolset{
		ID:             toolsetID.String(),
		ProjectID:      projectID.String(),
		OrganizationID: organizationID,
		ToolsetVersion: 1,
		Tools:          tools,
	}

	sourceHTTPGroupA := []string{"http_op_0", "http_op_1", "http_op_2"}
	anyFunctionOrGroupA := slices.Concat(sourceHTTPGroupA, functionNames)

	cases := []struct {
		name     string
		mode     MatchMode
		tags     []string
		limit    int
		eligible []string
		wantLen  int
	}{
		{name: "any no tags approximate", mode: MatchModeAny, tags: nil, limit: 3, eligible: allNames, wantLen: 3},
		{name: "any no tags exact", mode: MatchModeAny, tags: nil, limit: 50, eligible: allNames, wantLen: 8},
		{name: "any one tag approximate", mode: MatchModeAny, tags: []string{"group:a"}, limit: 2, eligible: groupA, wantLen: 2},
		{name: "any one tag exact", mode: MatchModeAny, tags: []string{"group:a"}, limit: 50, eligible: groupA, wantLen: 4},
		{name: "any two tags approximate", mode: MatchModeAny, tags: []string{"source:function", "group:a"}, limit: 4, eligible: anyFunctionOrGroupA, wantLen: 4},
		{name: "any two tags exact", mode: MatchModeAny, tags: []string{"source:function", "group:a"}, limit: 50, eligible: anyFunctionOrGroupA, wantLen: 5},
		{name: "all no tags approximate", mode: MatchModeAll, tags: nil, limit: 3, eligible: allNames, wantLen: 3},
		{name: "all no tags exact", mode: MatchModeAll, tags: nil, limit: 50, eligible: allNames, wantLen: 8},
		{name: "all two tags approximate", mode: MatchModeAll, tags: []string{"source:http", "group:a"}, limit: 2, eligible: sourceHTTPGroupA, wantLen: 2},
		{name: "all two tags exact", mode: MatchModeAll, tags: []string{"source:http", "group:a"}, limit: 50, eligible: sourceHTTPGroupA, wantLen: 3},
		{name: "all function tags exact", mode: MatchModeAll, tags: []string{"source:function", "group:a"}, limit: 50, eligible: []string{"function_op_0"}, wantLen: 1},
		{name: "all unmatched tags", mode: MatchModeAll, tags: []string{"source:function", "source:http"}, limit: 50, eligible: []string{}, wantLen: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			matches, err := store.SearchToolsetTools(t.Context(), toolset, SearchToolsOptions{
				Query:     "find " + tc.name,
				Tags:      tc.tags,
				MatchMode: tc.mode,
				Limit:     tc.limit,
			})
			require.NoError(t, err)
			require.Len(t, matches, tc.wantLen)

			names := make([]string, 0, len(matches))
			for _, match := range matches {
				require.Contains(t, tc.eligible, match.ToolName)
				for _, tag := range tc.tags {
					if tc.mode == MatchModeAll {
						require.Contains(t, match.Tags, tag)
					}
				}
				names = append(names, match.ToolName)
			}
			if tc.wantLen == len(tc.eligible) {
				require.ElementsMatch(t, tc.eligible, names)
			}
		})
	}
}
