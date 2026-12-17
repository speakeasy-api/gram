package platformmcp

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/contentmac"
	"github.com/speakeasy-api/gram/server/internal/contentmac/contentmactest"
)

func TestValidateFeedbackInputRejectsSensitiveOrOutOfBoundsValues(t *testing.T) {
	t.Parallel()

	rating := 5
	for _, input := range []FeedbackInput{
		{Category: "success", Rating: &rating, ToolName: "get_platform_context", Note: "Helpful possession details", IdempotencyKey: "feedback-1"},
		{Category: "unknown", IdempotencyKey: "feedback-2"},
		{Category: "success", Rating: new(6), IdempotencyKey: "feedback-3"},
		{Category: "success", ToolName: "remote_tool", IdempotencyKey: "feedback-4"},
		{Category: "success", Note: "https://unsafe.invalid", IdempotencyKey: "feedback-5"},
		{Category: "success", Note: "contact@example.invalid", IdempotencyKey: "feedback-6"},
		{Category: "success", Note: "Cookie: session=value", IdempotencyKey: "feedback-7"},
		{Category: "success", Note: "mailto:person", IdempotencyKey: "feedback-8"},
		{Category: "success", Note: "request urn:user:example", IdempotencyKey: "feedback-9"},
		{Category: "success", Note: "id 6b5f8805-01d1-4d1b-bf35-125a38f3db84", IdempotencyKey: "feedback-10"},
		{Category: "success", Note: "//unsafe.invalid/path", IdempotencyKey: "feedback-11"},
		{Category: "success", Note: "unsafe.invalid/path", IdempotencyKey: "feedback-12"},
		{Category: "success", Note: "promo:SAVE50", IdempotencyKey: "feedback-13"},
		{Category: "success", Note: "sessionId copied", IdempotencyKey: "feedback-14"},
		{Category: "success", Note: "mySession value", IdempotencyKey: "feedback-15"},
		{Category: "success", Note: "cookieValue copied", IdempotencyKey: "feedback-16"},
		{Category: "success", Note: strings.Repeat("a", 501), IdempotencyKey: "feedback-17"},
		{Category: "success", IdempotencyKey: strings.Repeat("a", 129)},
	} {
		err := validateFeedbackInput(testPrincipal(), input)
		if input.IdempotencyKey == "feedback-1" {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, ErrFeedbackInvalid)
		}
	}
}

func TestValidateFeedbackInputAcceptsRegisteredTools(t *testing.T) {
	t.Parallel()

	for _, toolName := range []string{"attach_platform_mcp_identity_provider", "list_plugin_assignments", "get_my_mcp_access", "get_my_mcp_connection_status", operationAssignMCPAccessRole} {
		err := validateFeedbackInput(testPrincipal(), FeedbackInput{
			Category:       "success",
			ToolName:       toolName,
			IdempotencyKey: "feedback-registered-tool",
		})
		require.NoError(t, err, toolName)
	}
}

func TestFeedbackNoteSafeTextAllowsOrdinaryPunctuationAndRejectsIdentifiers(t *testing.T) {
	t.Parallel()

	for _, note := range []string{"Note: helpful", "The setup failed.", "v1.2", "5/5", "12:30", "3:1", "Useful and/or clear", "Helpful possession details", "For example, use e.g. the selected project.", "That is i.e. expected."} {
		require.True(t, feedbackNoteSafeText(note), note)
	}
	for _, note := range []string{"https://unsafe.invalid", "unsafe.invalid", "unsafe.invalid/path", "unsafe.invalid:8443", "unsafe.invalid?key=value", "127.0.0.1", "127.0.0.1:8080", "2001:db8::1", "//unsafe.invalid/path", "(//unsafe.invalid/path)", "İCookie: value", "SessionToken copied"} {
		require.False(t, feedbackNoteSafeText(note), note)
	}
}

func TestFeedbackInputHashIncludesEveryAcceptedField(t *testing.T) {
	t.Parallel()

	service := NewFeedbackService(nil, contentmactest.Keyring{})
	rating := 4
	success := true
	input := FeedbackInput{Category: "success", Rating: &rating, Success: &success, ToolName: "get_mcp", FailureCategory: "unavailable", Note: "Useful", IdempotencyKey: "ignored"}
	original, err := service.feedbackInputHashes("org", input)
	require.NoError(t, err)
	input.Note = "Different"
	changed, err := service.feedbackInputHashes("org", input)
	require.NoError(t, err)

	require.NotEqual(t, original[0], changed[0])
}

func TestFeedbackInputHashIsKeyedAndMatchesOlderPepperVersions(t *testing.T) {
	t.Parallel()

	service := NewFeedbackService(nil, contentmactest.Keyring{})
	input := FeedbackInput{Category: "other", Note: "Useful", IdempotencyKey: "ignored"}
	hashes, err := service.feedbackInputHashes("org", input)
	require.NoError(t, err)
	other, err := service.feedbackInputHashes("other-org", input)
	require.NoError(t, err)

	digest := sha256.Sum256([]byte(strings.Join([]string{"other", "", "", "", "", "Useful"}, "\x00")))
	require.Len(t, hashes, 2)
	require.True(t, strings.HasPrefix(hashes[0], "v2:"), "stored under the current pepper version")
	require.True(t, strings.HasPrefix(hashes[1], "v1:"), "older pepper versions still match")
	require.NotContains(t, hashes, hex.EncodeToString(digest[:]), "the unkeyed digest no longer matches")
	require.NotEqual(t, hashes[0], other[0], "keyed per organization")

	_, err = NewFeedbackService(nil, nil).feedbackInputHashes("org", input)
	require.ErrorIs(t, err, contentmac.ErrUnavailable)
}
