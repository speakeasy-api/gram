package glint

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/analysis/analysistest"
)

func TestNoDirectChatMessageInsert(t *testing.T) {
	t.Parallel()

	const hooks = "github.com/speakeasy-api/gram/server/internal/hooks"
	testdata := analysistest.TestData()
	analysistest.Run(t, testdata, newNoDirectChatMessageInsertAnalyzerWith(noDirectChatMessageInsertSettings{}, map[string]string{
		hooks + ".Seed": "test",
	}), hooks)
}

// A :copyfrom query has no SQL constant, so the parser writes the INSERT that
// its CopyFrom call runs. Both insert rules read that SQL.
func TestParseSqlcQueriesCopyFrom(t *testing.T) {
	t.Parallel()

	file := filepath.Join(analysistest.TestData(), "src/github.com/speakeasy-api/gram/server/internal/chat/repo/copyfrom.go")
	queries := parseSqlcQueries(file)

	require.True(t, sqlInsertsChatMessage(queries["CreateChatMessage"]))
	require.True(t, sqlInsertsPlaintextTranscript(queries["CreateChatMessage"]), "noplaintexttranscriptread sees the content column")
	require.False(t, sqlInsertsChatMessage(queries["CreateChatContentPart"]), "another table")
	require.NotContains(t, queries, "New", "a function without CopyFrom is not a query")
}

func TestSQLInsertsChatMessage(t *testing.T) {
	t.Parallel()

	cases := map[string]bool{
		"INSERT INTO chat_messages (id) VALUES ($1)":                                true,
		`INSERT INTO "chat_messages" ("id") VALUES ($1)`:                            true,
		"INSERT INTO public.chat_messages (id) VALUES ($1)":                         true,
		`INSERT INTO "public"."chat_messages" ("id") VALUES ($1)`:                   true,
		"INSERT INTO archive.chat_messages (id) VALUES ($1)":                        false,
		`INSERT INTO "archive"."chat_messages" ("id") VALUES ($1)`:                  false,
		"-- name: Copy :copyfrom\nINSERT INTO public.chat_messages (id) VALUES ()":  true,
		"-- name: Copy :copyfrom\nINSERT INTO archive.chat_messages (id) VALUES ()": false,
		"INSERT INTO chat_message_transcripts (message_id) VALUES ($1)":             false,
		"-- INSERT INTO chat_messages\nSELECT id FROM chat_messages":                false,
		"SELECT 'insert into chat_messages' AS note FROM chat_messages LIMIT 1":     false,
	}
	for sql, want := range cases {
		require.Equal(t, want, sqlInsertsChatMessage(sql), sql)
	}
}
