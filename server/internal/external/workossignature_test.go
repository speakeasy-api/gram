package external

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"

	"github.com/stretchr/testify/require"
	"github.com/workos/workos-go/v6/pkg/webhooks"

	gen "github.com/speakeasy-api/gram/server/gen/external"
)

func TestWellFormedWorkOSSignature(t *testing.T) {
	t.Parallel()

	digest := strings.Repeat("a1", 32)

	tests := []struct {
		name   string
		header string
		want   bool
	}{
		{name: "workos format with space", header: "t=1700000000000, v1=" + digest, want: true},
		{name: "workos format without space", header: "t=1700000000000,v1=" + digest, want: true},
		{name: "uppercase hex", header: "t=1700000000000, v1=" + strings.ToUpper(digest), want: true},
		{name: "single character parts", header: "a,b", want: false},
		{name: "short signature part", header: "a,abc", want: false},
		{name: "empty parts", header: ",", want: false},
		{name: "no comma", header: "t=1700000000000", want: false},
		{name: "three parts", header: "t=1, v1=" + digest + ", v1=" + digest, want: false},
		{name: "missing timestamp prefix", header: "1700000000000, v1=" + digest, want: false},
		{name: "empty timestamp", header: "t=, v1=" + digest, want: false},
		{name: "non numeric timestamp", header: "t=abc, v1=" + digest, want: false},
		{name: "negative timestamp", header: "t=-1, v1=" + digest, want: false},
		{name: "missing signature prefix", header: "t=1700000000000, " + digest, want: false},
		{name: "wrong signature version", header: "t=1700000000000, v0=" + digest, want: false},
		{name: "empty signature", header: "t=1700000000000, v1=", want: false},
		{name: "non hex signature", header: "t=1700000000000, v1=zz", want: false},
		{name: "swapped parts", header: "v1=" + digest + ", t=1700000000000", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, wellFormedWorkOSSignature(tt.header))
		})
	}
}

// Every header the check accepts must be safe to hand to the v6 webhooks
// client, which panics on parts shorter than its fixed prefixes.
func TestWellFormedWorkOSSignatureIsSafeForWebhooksClient(t *testing.T) {
	t.Parallel()

	client := webhooks.NewClient("secret")
	headers := []string{
		"t=1,v1=a",
		"t=1, v1=a",
		"t=1700000000000, v1=" + strings.Repeat("0", 64),
	}
	for _, header := range headers {
		require.True(t, wellFormedWorkOSSignature(header), header)
		require.NotPanics(t, func() {
			_, err := client.ValidatePayload(header, "{}")
			require.Error(t, err)
		}, header)
	}
}

func TestWellFormedWorkOSSignatureAcceptsSignedHeader(t *testing.T) {
	t.Parallel()

	const secret = "secret"
	const body = `{"event":"user.created","data":{"id":"user_1"}}`
	timestamp := strconv.FormatInt(time.Now().UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "." + body))
	header := "t=" + timestamp + ", v1=" + hex.EncodeToString(mac.Sum(nil))

	require.True(t, wellFormedWorkOSSignature(header))
	_, err := webhooks.NewClient(secret).ValidatePayload(header, body)
	require.NoError(t, err)
}

type recordingBody struct {
	reads int
}

func (b *recordingBody) Read([]byte) (int, error) {
	b.reads++
	return 0, errors.New("body read failed")
}

func (b *recordingBody) Close() error { return nil }

func TestReceiveWorkOSWebhookRejectsMalformedHeaderBeforeReadingBody(t *testing.T) {
	t.Parallel()

	handler := &WebhookHandler{logger: testenv.NewLogger(t), webhooksClient: webhooks.NewClient("secret")}
	body := &recordingBody{}
	signature := "a,b"

	err := handler.ReceiveWorkOSWebhook(t.Context(), &gen.ReceiveWorkOSWebhookPayload{WorkosSignature: &signature}, body)

	var shareable *oops.ShareableError
	require.ErrorAs(t, err, &shareable)
	require.Equal(t, oops.CodeUnauthorized, shareable.Code)
	require.Zero(t, body.reads)
}
