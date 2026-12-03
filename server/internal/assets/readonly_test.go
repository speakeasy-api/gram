package assets_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/gen/assets"
	"github.com/speakeasy-api/gram/server/internal/constants"
	"github.com/speakeasy-api/gram/server/internal/contextvalues"
	"github.com/speakeasy-api/gram/server/internal/oops"
)

func TestDemoOrganizationAssetsAreReadOnly(t *testing.T) {
	t.Parallel()
	ctx, ti := newTestAssetsService(t)

	authCtx, ok := contextvalues.GetAuthContext(ctx)
	require.True(t, ok)
	copied := *authCtx
	copied.ActiveOrganizationID = constants.DemoOrganizationID
	demo := contextvalues.SetAuthContext(ctx, &copied)

	// A fetch the guard lets through would reach this server.
	var fetched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetched.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)

	body := func() io.ReadCloser { return io.NopCloser(strings.NewReader("content")) }
	length := int64(len("content"))
	writes := map[string]func() error{
		"upload image": func() error {
			return errOf(ti.service.UploadImage(demo, &assets.UploadImageForm{ApikeyToken: nil, SessionToken: nil, ProjectSlugInput: nil, ContentType: "image/png", ContentLength: length}, body()))
		},
		"upload functions": func() error {
			return errOf(ti.service.UploadFunctions(demo, &assets.UploadFunctionsForm{ApikeyToken: nil, SessionToken: nil, ProjectSlugInput: nil, ContentType: "application/zip", ContentLength: length}, body()))
		},
		"upload openapi": func() error {
			return errOf(ti.service.UploadOpenAPIv3(demo, &assets.UploadOpenAPIv3Form{ApikeyToken: nil, SessionToken: nil, ProjectSlugInput: nil, ContentType: "application/json", ContentLength: length}, body()))
		},
		"upload chat attachment": func() error {
			return errOf(ti.service.UploadChatAttachment(demo, &assets.UploadChatAttachmentForm{ApikeyToken: nil, SessionToken: nil, ProjectSlugInput: nil, ChatSessionsToken: nil, ContentType: "image/png", ContentLength: length}, body()))
		},
		"fetch openapi from url": func() error {
			return errOf(ti.service.FetchOpenAPIv3FromURL(demo, &assets.FetchOpenAPIv3FromURLForm{ApikeyToken: nil, SessionToken: nil, ProjectSlugInput: nil, URL: server.URL + "/openapi.json"}))
		},
		"fetch image from url": func() error {
			return errOf(ti.service.FetchImageFromURL(demo, &assets.FetchImageFromURLForm{ApikeyToken: nil, SessionToken: nil, ProjectSlugInput: nil, URL: server.URL + "/image.png"}))
		},
		"fetch image asset from url": func() error {
			return errOf(ti.service.FetchImageAssetFromURL(demo, server.URL+"/favicon.ico"))
		},
	}
	for name, write := range writes {
		err := write()
		require.Error(t, err, name)
		var shareErr *oops.ShareableError
		require.ErrorAs(t, err, &shareErr, name)
		require.Equal(t, oops.CodeForbidden, shareErr.Code, "%s: %v", name, err)
	}
	require.Zero(t, fetched.Load(), "a refused fetch never leaves the server")

	listed, err := ti.service.ListAssets(demo, &assets.ListAssetsPayload{SessionToken: nil, ProjectSlugInput: nil, ApikeyToken: nil})
	require.NoError(t, err, "a demo visitor still lists assets")
	require.Empty(t, listed.Assets, "no refused write stored an asset")
}

// errOf keeps only the error of a call, so a table of writes can compare
// each one's refusal.
func errOf[T any](_ T, err error) error { return err }
