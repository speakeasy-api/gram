package chat_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"path"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assets"
	"github.com/speakeasy-api/gram/server/internal/assets/assetstest"
	"github.com/speakeasy-api/gram/server/internal/chat"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/speakeasy-api/gram/server/internal/thirdparty/openrouter"
)

// countingBlobStore wraps a BlobStore and records every Write call so tests
// can assert that in-batch dedup avoids redundant uploads.
type countingBlobStore struct {
	inner  assets.BlobStore
	mu     sync.Mutex
	writes int
}

func newCountingBlobStore(t *testing.T) *countingBlobStore {
	t.Helper()
	return &countingBlobStore{inner: assetstest.NewTestBlobStore(t)}
}

func (c *countingBlobStore) writeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes
}

func (c *countingBlobStore) Exists(ctx context.Context, u *url.URL) (bool, error) {
	ok, err := c.inner.Exists(ctx, u)
	if err != nil {
		return false, fmt.Errorf("countingBlobStore exists: %w", err)
	}
	return ok, nil
}

func (c *countingBlobStore) Read(ctx context.Context, u *url.URL) (io.ReadCloser, error) {
	rc, err := c.inner.Read(ctx, u)
	if err != nil {
		return nil, fmt.Errorf("countingBlobStore read: %w", err)
	}
	return rc, nil
}

func (c *countingBlobStore) ReadAt(ctx context.Context, u *url.URL) (assets.ReaderAtCloser, int64, error) {
	r, n, err := c.inner.ReadAt(ctx, u)
	if err != nil {
		return nil, 0, fmt.Errorf("countingBlobStore readAt: %w", err)
	}
	return r, n, nil
}

func (c *countingBlobStore) Write(ctx context.Context, p string, ct string, cl int64) (io.WriteCloser, *url.URL, error) {
	c.mu.Lock()
	c.writes++
	c.mu.Unlock()
	w, u, err := c.inner.Write(ctx, p, ct, cl)
	if err != nil {
		return nil, nil, fmt.Errorf("countingBlobStore write: %w", err)
	}
	return w, u, nil
}

func (c *countingBlobStore) Delete(ctx context.Context, u *url.URL) error {
	if err := c.inner.Delete(ctx, u); err != nil {
		return fmt.Errorf("countingBlobStore delete: %w", err)
	}
	return nil
}

func (c *countingBlobStore) PresignRead(ctx context.Context, p string, ttl time.Duration) (*url.URL, error) {
	u, err := c.inner.PresignRead(ctx, p, ttl)
	if err != nil {
		return nil, fmt.Errorf("countingBlobStore presignRead: %w", err)
	}
	return u, nil
}

// Rows with identical content within a single batch share one asset.
// storeMessages must dispatch a single upload per unique content and fan the
// resulting asset URL out to every duplicate row.
func TestStoreMessages_DeduplicatesIdenticalContentWrites(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	ctx, conn, projectID, orgID := t.Context(), ti.conn, ti.projectID, ti.orgID

	counting := newCountingBlobStore(t)
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), conn, counting)
	t.Cleanup(func() { _ = shutdown(t.Context()) })

	s := chat.NewChatMessageCaptureStrategy(testenv.NewLogger(t), testenv.NewMeterProvider(t), conn, writer)
	chatID := uuid.New()

	// Two user messages with identical content + one distinct system message.
	// Three rows total; two unique contents.
	req := makeRequest(chatID, projectID, orgID,
		openrouter.CreateMessageUser("hello"),
		openrouter.CreateMessageUser("hello"),
		openrouter.CreateMessageSystem("preamble"),
	)

	_, err := s.StartOrResumeChat(ctx, req)
	require.NoError(t, err)

	rows := listAllMessages(t, ctx, conn, chatID, projectID)
	require.Len(t, rows, 3)

	require.Equal(t, 2, counting.writeCount(), "one Write per unique content, not per row")

	var userURLs []string
	for _, r := range rows {
		if r.Role == "user" {
			userURLs = append(userURLs, r.ContentAssetUrl.String)
		}
	}
	require.Len(t, userURLs, 2)
	require.NotEmpty(t, userURLs[0])
	require.Equal(t, userURLs[0], userURLs[1], "duplicate-content rows must share the same content_asset_url")
}

// A stored message asset path must not be derivable from the content, or
// anyone with the database could confirm guessed content.
func TestStoreMessages_AssetPathDoesNotRevealContent(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	ctx, conn, projectID, orgID := t.Context(), ti.conn, ti.projectID, ti.orgID

	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), conn, ti.assets)
	t.Cleanup(func() { _ = shutdown(t.Context()) })

	s := chat.NewChatMessageCaptureStrategy(testenv.NewLogger(t), testenv.NewMeterProvider(t), conn, writer)
	firstChatID, secondChatID := uuid.New(), uuid.New()

	_, err := s.StartOrResumeChat(ctx, makeRequest(firstChatID, projectID, orgID, openrouter.CreateMessageUser("guessable")))
	require.NoError(t, err)
	_, err = s.StartOrResumeChat(ctx, makeRequest(secondChatID, projectID, orgID, openrouter.CreateMessageUser("guessable")))
	require.NoError(t, err)

	firstRows := listAllMessages(t, ctx, conn, firstChatID, projectID)
	require.Len(t, firstRows, 1)
	secondRows := listAllMessages(t, ctx, conn, secondChatID, projectID)
	require.Len(t, secondRows, 1)

	firstName := path.Base(firstRows[0].ContentAssetUrl.String)
	secondName := path.Base(secondRows[0].ContentAssetUrl.String)
	require.NotEqual(t, firstName, secondName, "identical content must not produce the same asset name")

	assetURL, err := url.Parse(firstRows[0].ContentAssetUrl.String)
	require.NoError(t, err)
	rc, err := ti.assets.Read(ctx, assetURL)
	require.NoError(t, err)
	stored, err := io.ReadAll(rc)
	require.NoError(t, rc.Close())
	require.NoError(t, err)

	digest := sha256.Sum256(stored)
	require.NotContains(t, firstRows[0].ContentAssetUrl.String, hex.EncodeToString(digest[:]))
}

// Content parts (tool results and attachments) get one randomly named asset
// per distinct content in a batch.
func TestWriteContentPartAssets_RandomNamesSharedByDuplicates(t *testing.T) {
	t.Parallel()

	ti := newTestChatService(t)
	ctx := t.Context()

	counting := newCountingBlobStore(t)
	writer, shutdown := chat.NewChatMessageWriter(testenv.NewLogger(t), ti.conn, counting)
	t.Cleanup(func() { _ = shutdown(t.Context()) })

	chatID := uuid.New()
	content := []byte("tool result")

	urls, err := writer.WriteContentPartAssets(ctx, ti.projectID, chatID, [][]byte{content, content, []byte("other")})
	require.NoError(t, err)
	require.Len(t, urls, 3)
	require.Equal(t, 2, counting.writeCount(), "one Write per unique content")
	require.Equal(t, urls[0], urls[1], "duplicate content shares one asset")
	require.NotEqual(t, urls[0], urls[2])

	again, err := writer.WriteContentPartAsset(ctx, ti.projectID, chatID, content)
	require.NoError(t, err)
	require.NotEqual(t, urls[0], again, "a later write of the same content gets a fresh name")

	digest := sha256.Sum256(content)
	for _, u := range append(urls, again) {
		require.Contains(t, u, "/content-parts/")
		require.NotContains(t, u, hex.EncodeToString(digest[:]))
	}
}
