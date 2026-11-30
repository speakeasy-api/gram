package glint

import (
	"go/ast"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const (
	noDirectChatMessageInsertAnalyzer = "nodirectchatmessageinsert"
	noDirectChatMessageInsertMessage  = "write chat messages through chat.ChatMessageWriter so risk observers run and encrypted transcripts are sealed in the same transaction"

	chatRepoPkgPath            = "github.com/speakeasy-api/gram/server/internal/chat/repo"
	chatPkgPath                = "github.com/speakeasy-api/gram/server/internal/chat"
	transcriptStoreRepoPkgPath = "github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/repo"
	transcriptStorePkgPath     = "github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
	transcriptFixturesPkgPath  = "github.com/speakeasy-api/gram/server/internal/chat/transcriptstore/fixturerepo"
	riskRepoPkgPath            = "github.com/speakeasy-api/gram/server/internal/risk/repo"
	testenvRepoPkgPath         = "github.com/speakeasy-api/gram/server/internal/testenv/testrepo"
)

// testsOnly marks a query that only test files may call.
const testsOnly = ""

// chatMessageWriteQueries maps each sqlc package to the generated queries
// that write chat_messages' protected fields or its transcript tables, and,
// per query, the one package allowed to call it. testsOnly means test files
// only. A test in internal/chat/transcriptstore checks this list against
// every SQL file, so a new write query fails CI until it is listed here.
var chatMessageWriteQueries = map[string]map[string]string{
	// transcriptstore runs the production copies of these three inserts. They
	// stay in chat/repo because the writer's API uses their param types.
	chatRepoPkgPath: {
		"CreateChatMessage":              testsOnly,
		"UpsertCorrelatedChatMessage":    testsOnly,
		"CreateExternalChatMessage":      testsOnly,
		"CreateChatMessageReturningID":   testsOnly,
		"CreateChatMessageWithToolCalls": testsOnly,
		"SeedChatMessage":                testsOnly,
		"SeedChatMessageContent":         testsOnly,
		"SeedChatMessageWithSource":      testsOnly,
		"SeedChatTranscriptMessage":      testsOnly,
	},
	transcriptStoreRepoPkgPath: {
		"InsertChatMessages":          transcriptStorePkgPath,
		"InsertExternalChatMessage":   transcriptStorePkgPath,
		"UpsertCorrelatedChatMessage": transcriptStorePkgPath,
		"WriteChatMessage":            transcriptStorePkgPath,
		"Capture":                     transcriptStorePkgPath,
		"UpdateMessageMetadata":       transcriptStorePkgPath,
		"DeleteToolCallIDs":           transcriptStorePkgPath,
		"InsertToolCallIDs":           transcriptStorePkgPath,
	},
	transcriptFixturesPkgPath: {
		"CreateMessage":     testsOnly,
		"ChangeContent":     testsOnly,
		"ReplaceCiphertext": testsOnly,
		"ChangeNotes":       testsOnly,
		"RaceContent":       testsOnly,
		"RaceRawContent":    testsOnly,
		"SetJSONField":      testsOnly,
		"SetStorageError":   testsOnly,
		"InsertTranscript":  testsOnly,
		"SetToolCalls":      testsOnly,
		"MakeLegacyCopy":    testsOnly,
	},
	riskRepoPkgPath: {
		"CreateChatMessageForTest":              testsOnly,
		"CreateChatMessageWithToolCallsForTest": testsOnly,
		"CreateJudgeWindowMessageForTest":       testsOnly,
	},
	testenvRepoPkgPath: {
		"InsertChatMessage":                   testsOnly,
		"SeedCapturedAgentChatMessageFixture": testsOnly,
	},
}

// chatMessageWriteMethods maps each type that writes chat messages to its
// write methods and, per method, the one package allowed to call it outside
// tests. Transcripts is called only by the chat writer, so every other package
// writes through chat.ChatMessageWriter. Store's writes are internal to
// transcriptstore.
var chatMessageWriteMethods = map[string]map[string]string{
	transcriptStorePkgPath + ".Transcripts": {
		"Begin":                       chatPkgPath,
		"InsertChatMessages":          chatPkgPath,
		"InsertExternalChatMessage":   chatPkgPath,
		"UpsertCorrelatedChatMessage": chatPkgPath,
		"UpdateChatMessage":           chatPkgPath,
	},
	transcriptStorePkgPath + ".Store": {
		"UpdateChatMessage":  transcriptStorePkgPath,
		"ResealChatMessages": transcriptStorePkgPath,
		"Backfill":           transcriptStorePkgPath,
	},
}

// allowedCaller returns the package allowed to call fn and whether fn is a
// guarded chat message write at all.
func allowedCaller(fn *types.Func) (string, bool) {
	if allowed, ok := chatMessageWriteQueries[fn.Pkg().Path()][fn.Name()]; ok {
		return allowed, true
	}
	sig, ok := fn.Type().(*types.Signature)
	if !ok || sig.Recv() == nil {
		return "", false
	}
	recv := sig.Recv().Type()
	if ptr, ok := recv.(*types.Pointer); ok {
		recv = ptr.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return "", false
	}
	allowed, ok := chatMessageWriteMethods[named.Obj().Pkg().Path()+"."+named.Obj().Name()][fn.Name()]
	return allowed, ok
}

type noDirectChatMessageInsertSettings struct {
	Disabled bool `json:"disabled"`
}

// newNoDirectChatMessageInsertAnalyzer flags production code that calls a
// chat message write query, or a Transcripts or Store write method, outside
// the package that owns it. Test files may seed rows directly.
func newNoDirectChatMessageInsertAnalyzer(rule noDirectChatMessageInsertSettings) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     noDirectChatMessageInsertAnalyzer,
		Doc:      noDirectChatMessageInsertMessage,
		Requires: []*analysis.Analyzer{inspect.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

			ins.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(node ast.Node) {
				callExpr := node.(*ast.CallExpr)

				selectorExpr, ok := callExpr.Fun.(*ast.SelectorExpr)
				if !ok {
					return
				}

				called, ok := pass.TypesInfo.Uses[selectorExpr.Sel].(*types.Func)
				if !ok || called.Pkg() == nil {
					return
				}

				allowed, ok := allowedCaller(called)
				if !ok {
					return
				}

				if allowed != testsOnly && pass.Pkg.Path() == allowed {
					return
				}

				if strings.HasSuffix(pass.Fset.File(callExpr.Pos()).Name(), "_test.go") {
					return
				}

				pass.ReportRangef(callExpr, "do not call %s directly; %s", called.Name(), noDirectChatMessageInsertMessage)
			})

			return nil, nil
		},
	}
}
