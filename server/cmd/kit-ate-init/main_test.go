package main

import (
	"archive/tar"
	"bytes"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/assistants/ateproof"
)

func testArchive(t *testing.T, names []string) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, name := range names {
		data := []byte("fixture")
		if name == ".kit/credentials/gateway-token" {
			data = []byte(strings.Repeat("x", 43))
		}
		require.NoError(t, w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}))
		_, err := w.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return b.Bytes()
}

func TestBootstrapLaunchesOnce(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	s, err := newInitializer(homeDir, pub)
	require.NoError(t, err)

	post := func(path string, body []byte) int {
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
		r.Header.Set(ateproof.Header, ateproof.Sign(priv, s.nonce[:], body))
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w.Code
	}

	archive := testArchive(t, bootstrapFiles)
	_, other, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	for _, signature := range []string{"", ateproof.Sign(other, s.nonce[:], archive), ateproof.Sign(priv, make([]byte, ateproof.NonceSize), archive)} {
		req := httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(archive))
		req.Header.Set(ateproof.Header, signature)
		denied := httptest.NewRecorder()
		s.ServeHTTP(denied, req)
		require.Equal(t, http.StatusForbidden, denied.Code)
		require.False(t, s.started)
	}

	require.Equal(t, http.StatusNoContent, post("/bootstrap", archive))

	select {
	case <-s.launch:
	default:
		t.Fatal("Kit was not launched after bootstrap")
	}

	// Identical re-POST is idempotent (204); a different body is rejected (409).
	require.Equal(t, http.StatusNoContent, post("/bootstrap", archive))

	var diffBuf bytes.Buffer
	tw := tar.NewWriter(&diffBuf)
	for _, name := range bootstrapFiles {
		data := []byte("different-fixture")
		if name == ".kit/credentials/gateway-token" {
			data = []byte(strings.Repeat("y", 43))
		}
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(data)), Typeflag: tar.TypeReg}))
		_, err := tw.Write(data)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.Equal(t, http.StatusConflict, post("/bootstrap", diffBuf.Bytes()))

	_, err = os.Stat(filepath.Join(homeDir, ".kit/ate-initialized"))
	require.NoError(t, err)

	// Resuming from a durable rootfs snapshot launches Kit immediately without /bootstrap.
	restored, err := newInitializer(homeDir, pub)
	require.NoError(t, err)
	select {
	case <-restored.launch:
	default:
		t.Fatal("resumed actor did not launch Kit immediately")
	}

	r := httptest.NewRequest(http.MethodPost, "/bootstrap", bytes.NewReader(archive))
	w := httptest.NewRecorder()
	r.Header.Set(ateproof.Header, ateproof.Sign(priv, restored.nonce[:], archive))
	restored.ServeHTTP(w, r)
	require.Equal(t, http.StatusConflict, w.Code)
}

func TestBootstrapRejectsTraversalAndSymlinks(t *testing.T) {
	t.Parallel()
	pub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	s, err := newInitializer(t.TempDir(), pub)
	require.NoError(t, err)

	require.Error(t, s.install(testArchive(t, append(append([]string{}, bootstrapFiles...), "../outside"))))

	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(s.home, ".kit")))
	require.Error(t, s.install(testArchive(t, bootstrapFiles)))

	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	require.Empty(t, entries)
}
