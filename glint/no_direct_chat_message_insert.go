package glint

import (
	"go/ast"
	"go/types"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const (
	noDirectChatMessageInsertAnalyzer = "nodirectchatmessageinsert"
	noDirectChatMessageInsertDoc      = "only transcriptstore may run a query that inserts into chat_messages; use chat.ChatMessageWriter so risk analysis observers are notified and encrypted transcripts are kept"
	noDirectChatMessageInsertMessage  = "do not call %q here: it inserts into chat_messages; use chat.ChatMessageWriter (Write, WriteTurn, WriteExternal or WriteCorrelated) so risk analysis observers are notified and encrypted transcripts are kept (caller %q)"
)

// sqlInsertChatMessage matches an INSERT into chat_messages, whichever columns
// it names. It reads the SQL that sqlc generated, so a new insert query is
// covered without editing this rule.
var sqlInsertChatMessage = regexp.MustCompile(`\binsert\s+into\s+chat_messages\b`)

type noDirectChatMessageInsertSettings struct {
	Disabled bool `json:"disabled"`
}

func newNoDirectChatMessageInsertAnalyzer(rule noDirectChatMessageInsertSettings) *analysis.Analyzer {
	return newNoDirectChatMessageInsertAnalyzerWith(rule, sanctionedPlaintextTranscriptReaders)
}

// newNoDirectChatMessageInsertAnalyzerWith takes the callers that may insert
// directly. It shares the sanctioned list of noplaintexttranscriptread: demo
// seed data for projects that never keep encrypted transcripts.
func newNoDirectChatMessageInsertAnalyzerWith(_ noDirectChatMessageInsertSettings, sanctioned map[string]string) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     noDirectChatMessageInsertAnalyzer,
		Doc:      noDirectChatMessageInsertDoc,
		Requires: []*analysis.Analyzer{inspect.Analyzer},
		Run: func(pass *analysis.Pass) (any, error) {
			// transcriptstore runs every chat message insert, so it keeps each
			// project's encrypted transcripts.
			if pass.Pkg.Path() == plaintextTranscriptStorePath || strings.HasPrefix(pass.Pkg.Path(), plaintextTranscriptStorePath+"/") {
				return nil, nil
			}

			ins := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
			queries := sqlcQueryCache{}

			ins.WithStack([]ast.Node{(*ast.SelectorExpr)(nil)}, func(node ast.Node, push bool, stack []ast.Node) bool {
				if !push {
					return true
				}
				sel := node.(*ast.SelectorExpr)

				// Tests seed chat messages directly to set up fixtures.
				if strings.HasSuffix(pass.Fset.Position(sel.Pos()).Filename, "_test.go") {
					return true
				}

				called, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
				if !ok || !isSqlcQueriesMethod(called) {
					return true
				}
				if !sqlInsertsChatMessage(queries.sql(pass, called)) {
					return true
				}

				caller := enclosingFuncName(pass, stack)
				if _, ok := sanctioned[caller]; ok {
					return true
				}

				pass.ReportRangef(sel, noDirectChatMessageInsertMessage, called.Name(), callerOrPackage(caller, pass))
				return true
			})

			return nil, nil
		},
	}
}

// sqlInsertsChatMessage reports whether a query inserts into chat_messages.
func sqlInsertsChatMessage(sql string) bool {
	return sqlInsertChatMessage.MatchString(normalizeSQL(sql))
}
