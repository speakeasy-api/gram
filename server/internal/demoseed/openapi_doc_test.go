package demoseed

import (
	"context"
	"crypto/sha256"
	"io"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
)

// createOnlyBlobStore keeps the first object written at a path and reports
// later writes to it as success without storing them, as the GCS store does.
type createOnlyBlobStore struct {
	assets.BlobStore
	written map[string]*url.URL
}

func (c *createOnlyBlobStore) Write(ctx context.Context, objectPath string, contentType string, contentLength int64) (io.WriteCloser, *url.URL, error) {
	if u, ok := c.written[objectPath]; ok {
		return discardWriteCloser{}, u, nil
	}
	w, u, err := c.BlobStore.Write(ctx, objectPath, contentType, contentLength)
	if err != nil {
		return nil, nil, err //nolint:wrapcheck // test double passes the store's error through
	}
	c.written[objectPath] = u
	return w, u, nil
}

type discardWriteCloser struct{}

func (discardWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (discardWriteCloser) Close() error                { return nil }

// A reseed with a changed document must leave the new bytes at the URL it
// returns, even on a store that never replaces an object.
func TestWriteOpenAPIDocStoresChangedDocument(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	blob := &createOnlyBlobStore{BlobStore: assetstest.NewTestBlobStore(t), written: map[string]*url.URL{}}
	spec := LocalSpec()

	first, err := url.Parse("https://first.demoseed.test")
	require.NoError(t, err)
	second, err := url.Parse("https://second.demoseed.test")
	require.NoError(t, err)

	_, firstDoc, _, err := writeOpenAPIDoc(ctx, blob, spec.OrgSlug, first)
	require.NoError(t, err)
	objURL, secondDoc, secondSHA, err := writeOpenAPIDoc(ctx, blob, spec.OrgSlug, second)
	require.NoError(t, err)
	require.NotEqual(t, firstDoc, secondDoc, "the two server URLs should give different documents")

	rdr, err := blob.Read(ctx, objURL)
	require.NoError(t, err)
	t.Cleanup(func() { _ = rdr.Close() })
	stored, err := io.ReadAll(rdr)
	require.NoError(t, err)
	require.Equal(t, secondSHA, sha256.Sum256(stored), "the object at the returned URL should hold the second document")
}
