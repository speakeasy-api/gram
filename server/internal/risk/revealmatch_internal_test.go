package risk

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/risk/chrepo"
	"github.com/speakeasy-api/gram/server/internal/risk/maskdisplay"
)

func toolRequestAnchor(content, args string) RevealAnchor {
	var call unmaskToolCall
	call.ID = "call_1"
	call.Function.Name = "web_fetch"
	call.Function.Arguments = args
	return RevealAnchor{
		ChatID:        uuid.NullUUID{UUID: uuid.Nil, Valid: false},
		content:       content,
		contentOK:     true,
		isToolRequest: true,
		toolCalls:     []unmaskToolCall{call},
		partAssetURL:  "",
	}
}

func contentFinding(source, ruleID, match string, start int) *chrepo.RiskFindingUnmaskRow {
	return &chrepo.RiskFindingUnmaskRow{
		Source:        source,
		RuleID:        ruleID,
		StartPos:      int32(start),              // #nosec G115 -- fixture offsets are small constants.
		EndPos:        int32(start + len(match)), // #nosec G115 -- fixture offsets are small constants.
		MatchLen:      uint32(len(match)),        // #nosec G115 -- fixture matches are bounded literals.
		MatchRedacted: maskdisplay.Display(source, ruleID, match),
		Surface:       surfaceContent,
	}
}

// Gitleaks rows on tool-call messages stamped "content" index the composed
// scan surface. Only Gitleaks gets that fallback, and only when the slice
// reproduces the stored display string.
func TestCandidatesLegacyGitleaksContentFallback(t *testing.T) {
	t.Parallel()

	secret := "tok_content_stamp_1234567890"
	args := `{"url":"https://app.example.test/login?api_key=` + secret + `"}`
	anchor := toolRequestAnchor("", args)
	start := strings.Index(args, secret)
	matcher := &RevealMatcher{}

	legacyGitleaks := contentFinding("gitleaks", "generic-api-key", secret, start)
	match, ok := MatchingReconstruction(legacyGitleaks.MatchLen, matcher.Candidates(t.Context(), uuid.Nil, legacyGitleaks, anchor))
	require.True(t, ok)
	require.Equal(t, secret, match)

	staleCustomRule := contentFinding("custom_rule", "custom.token", secret, start)
	require.Empty(t, matcher.Candidates(t.Context(), uuid.Nil, staleCustomRule, anchor))

	staleGitleaks := contentFinding("gitleaks", "generic-api-key", "tok_other_value_000000000000", start)
	require.Empty(t, matcher.Candidates(t.Context(), uuid.Nil, staleGitleaks, anchor))
}

// Tool-call messages can be edited in place. A Gitleaks candidate whose
// offsets and length still fit must also reproduce the stored display, on the
// scan_surface route and on the direct prose route of a legacy content row.
func TestCandidatesGitleaksRejectsEditedText(t *testing.T) {
	t.Parallel()

	secret := "tok_content_stamp_1234567890"
	edited := "tok_replaced_value_000000000"
	args := `{"url":"https://app.example.test/login?api_key=` + secret + `"}`
	start := strings.Index(args, secret)
	matcher := &RevealMatcher{}

	original := toolRequestAnchor("", args)
	editedArgs := toolRequestAnchor("", strings.Replace(args, secret, edited, 1))
	expandedProse := toolRequestAnchor(strings.Repeat("x", start)+edited, args)

	row := contentFinding("gitleaks", "generic-api-key", secret, start)
	row.Surface = surfaceScanSurface
	require.NotEmpty(t, matcher.Candidates(t.Context(), uuid.Nil, row, original))
	require.Empty(t, matcher.Candidates(t.Context(), uuid.Nil, row, editedArgs))

	row.Surface = surfaceContent
	require.Empty(t, matcher.Candidates(t.Context(), uuid.Nil, row, expandedProse))
}
