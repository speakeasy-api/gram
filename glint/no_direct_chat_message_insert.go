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
	noDirectChatMessageInsertDoc      = "chat message insert queries are called only by transcriptstore; use chat.ChatMessageWriter so risk analysis observers are notified and encrypted transcripts are kept"
	noDirectChatMessageInsertMessage  = "do not call %s directly; use chat.ChatMessageWriter (Write, WriteTurn, WriteExternal or WriteCorrelated) to ensure risk analysis observers are notified and encrypted transcripts are kept"

	chatRepoPkgPath        = "github.com/speakeasy-api/gram/server/internal/chat/repo"
	transcriptstorePkgPath = "github.com/speakeasy-api/gram/server/internal/chat/transcriptstore"
)

// chatMessageInsertQueries lists every chat/repo query that inserts a chat
// message. Add a new insert query here so it cannot bypass the writer.
var chatMessageInsertQueries = map[string]struct{}{
	"CreateChatMessage":           {},
	"CreateExternalChatMessage":   {},
	"UpsertCorrelatedChatMessage": {},
}

type noDirectChatMessageInsertSettings struct {
	Disabled bool `json:"disabled"`
}

func newNoDirectChatMessageInsertAnalyzer(rule noDirectChatMessageInsertSettings) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     noDirectChatMessageInsertAnalyzer,
		Doc:      noDirectChatMessageInsertDoc,
		Requires: []*analysis.Analyzer{inspect.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			// transcriptstore runs every chat message insert, so it keeps each
			// project's encrypted transcripts.
			if pass.Pkg.Path() == transcriptstorePkgPath {
				return nil, nil
			}

			ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)

			ins.Preorder([]ast.Node{(*ast.CallExpr)(nil)}, func(node ast.Node) {
				callExpr := node.(*ast.CallExpr)

				selectorExpr, ok := callExpr.Fun.(*ast.SelectorExpr)
				if !ok {
					return
				}

				if _, ok := chatMessageInsertQueries[selectorExpr.Sel.Name]; !ok {
					return
				}

				called, ok := pass.TypesInfo.Uses[selectorExpr.Sel].(*types.Func)
				if !ok || called.Pkg() == nil {
					return
				}

				if called.Pkg().Path() != chatRepoPkgPath {
					return
				}

				// Tests seed chat messages directly to set up fixtures.
				if strings.HasSuffix(pass.Fset.Position(callExpr.Pos()).Filename, "_test.go") {
					return
				}

				pass.ReportRangef(callExpr, noDirectChatMessageInsertMessage, selectorExpr.Sel.Name)
			})

			return nil, nil
		},
	}
}
