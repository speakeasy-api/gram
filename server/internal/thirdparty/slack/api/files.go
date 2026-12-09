package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/speakeasy-api/gram/server/internal/o11y"
)

const (
	// MaxImageFileBytes caps a single downloaded Slack image at 10 MiB.
	MaxImageFileBytes = 10 * 1024 * 1024

	// imageFetchTimeout bounds the full resolve+download of one file.
	imageFetchTimeout = 30 * time.Second
)

var (
	errFileRedirectURL   = errors.New("refused Slack file redirect to an untrusted destination")
	errFileRedirectLimit = errors.New("stopped after 10 redirects")
)

// allowedImageMIMEs is the sniffed-MIME allowlist for downloaded files.
// Slack's declared mimetype is advisory only; the magic-byte sniff decides.
var allowedImageMIMEs = map[string]struct{}{
	"image/png":  {},
	"image/jpeg": {},
	"image/gif":  {},
	"image/webp": {},
}

// ImageFile is a validated image downloaded from Slack.
type ImageFile struct {
	FileID string
	Name   string
	Title  string
	// MimeType is the sniffed content type, not Slack's declared one.
	MimeType string
	Data     []byte
}

// DataURI renders the image as a data: URI suitable for an image_url
// content part.
func (f *ImageFile) DataURI() string {
	return "data:" + f.MimeType + ";base64," + base64.StdEncoding.EncodeToString(f.Data)
}

// ImageFileRef is a resolved-but-not-downloaded Slack image file: the
// metadata from files.info plus its validated private download URL.
type ImageFileRef struct {
	FileID string
	Name   string
	Title  string
	// MimeType is Slack's declared mimetype; the sniff at download time
	// decides what the content actually is.
	MimeType string
	Size     int64
	// DownloadURL is the validated private download URL. It always comes
	// from Slack's files.info response — never from a caller — and its host
	// passed checkFileURL, so a forged file record cannot point the server
	// at an arbitrary origin.
	DownloadURL string
}

// ResolveImageFile resolves a Slack file ID via files.info and validates its
// size and private download URL without downloading the content.
func (c *Client) ResolveImageFile(ctx context.Context, fileID string, token string) (*ImageFileRef, error) {
	if c.httpClient == nil {
		return nil, fmt.Errorf("slack HTTP client not configured")
	}

	body, err := c.CallWithToken(ctx, "files.info", map[string]any{"file": fileID}, token)
	if err != nil {
		return nil, err
	}

	var info struct {
		File struct {
			ID                 string `json:"id"`
			Name               string `json:"name"`
			Title              string `json:"title"`
			Mimetype           string `json:"mimetype"`
			Size               int64  `json:"size"`
			URLPrivateDownload string `json:"url_private_download"`
			URLPrivate         string `json:"url_private"`
		} `json:"file"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return nil, fmt.Errorf("decode files.info response: %w", err)
	}

	if info.File.Size > MaxImageFileBytes {
		return nil, fmt.Errorf("slack file %s is %d bytes, over the %d byte limit", fileID, info.File.Size, MaxImageFileBytes)
	}

	downloadURL := info.File.URLPrivateDownload
	if downloadURL == "" {
		downloadURL = info.File.URLPrivate
	}
	if downloadURL == "" {
		return nil, fmt.Errorf("slack file %s has no private download url", fileID)
	}

	parsed, err := url.Parse(downloadURL)
	if err != nil {
		return nil, fmt.Errorf("parse slack file url: %w", err)
	}
	if err := c.checkFileURL(parsed); err != nil {
		return nil, err
	}

	return &ImageFileRef{
		FileID:      info.File.ID,
		Name:        info.File.Name,
		Title:       info.File.Title,
		MimeType:    info.File.Mimetype,
		Size:        info.File.Size,
		DownloadURL: parsed.String(),
	}, nil
}

// FetchImageFile resolves a Slack file ID via files.info and downloads its
// private content with the supplied token. The downloaded bytes are capped
// at MaxImageFileBytes and magic-byte sniffed against an image allowlist.
func (c *Client) FetchImageFile(ctx context.Context, fileID string, token string) (*ImageFile, error) {
	ctx, cancel := context.WithTimeout(ctx, imageFetchTimeout)
	defer cancel()

	ref, err := c.ResolveImageFile(ctx, fileID, token)
	if err != nil {
		return nil, err
	}

	data, err := c.downloadFile(ctx, ref.DownloadURL, token)
	if err != nil {
		return nil, fmt.Errorf("download slack file %s: %w", fileID, err)
	}

	mime := http.DetectContentType(data)
	if _, ok := allowedImageMIMEs[mime]; !ok {
		return nil, fmt.Errorf("slack file %s content sniffed as %s, not an allowed image type", fileID, mime)
	}

	return &ImageFile{
		FileID:   ref.FileID,
		Name:     ref.Name,
		Title:    ref.Title,
		MimeType: mime,
		Data:     data,
	}, nil
}

func (c *Client) downloadFile(ctx context.Context, fileURL string, token string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fileURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)

	// Keep the shared client's transport, timeout, and redirect policy, but
	// also require each file redirect to pass the initial URL's trust checks.
	client := *c.httpClient
	checkRedirect := client.CheckRedirect
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if err := c.checkFileURL(req.URL); err != nil {
			return errFileRedirectURL
		}
		if checkRedirect != nil {
			return checkRedirect(req, via)
		}
		if len(via) >= 10 {
			return errFileRedirectLimit
		}
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		// net/http wraps a redirect refusal with the raw Location. Do not
		// propagate a potentially signed URL to callers that log this error.
		switch {
		case errors.Is(err, errFileRedirectURL):
			err = errFileRedirectURL
		case errors.Is(err, errFileRedirectLimit):
			err = errFileRedirectLimit
		}
		return nil, fmt.Errorf("get file content: %w", err)
	}
	defer o11y.NoLogDefer(func() error { return resp.Body.Close() })

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("file content request returned %d", resp.StatusCode)
	}
	if resp.ContentLength > MaxImageFileBytes {
		return nil, fmt.Errorf("file content is %d bytes, over the %d byte limit", resp.ContentLength, MaxImageFileBytes)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxImageFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read file content: %w", err)
	}
	if len(data) > MaxImageFileBytes {
		return nil, fmt.Errorf("file content exceeds the %d byte limit", MaxImageFileBytes)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("file content is empty")
	}
	return data, nil
}

// checkFileURL validates the resolved download URL before any request is
// made. A client pointed at a non-default API base (tests, Slack-compatible
// proxies) also trusts downloads from that same host — the base URL is set
// by our own code, so the origin that served files.info is a safe origin for
// the content it hands out.
func (c *Client) checkFileURL(u *url.URL) error {
	if c.baseURL != DefaultBaseURL {
		base, err := url.Parse(c.baseURL)
		if err == nil && base.Host != "" && u.Host == base.Host && u.Scheme == base.Scheme {
			return nil
		}
	}
	return validateSlackFileURL(u)
}

func validateSlackFileURL(u *url.URL) error {
	if u.Scheme != "https" {
		return fmt.Errorf("slack file url must use https, got %q", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host != "files.slack.com" && !strings.HasSuffix(host, ".slack.com") {
		return fmt.Errorf("slack file url host %q is not a slack.com host", host)
	}
	return nil
}
