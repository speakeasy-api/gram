package skilltree

import (
	"bytes"
	"mime"
	"strings"
	"unicode/utf8"
)

// textMediaTypes are the non-text/* media types whose content is text a
// reader can show as-is.
var textMediaTypes = map[string]bool{
	"application/json":       true,
	"application/javascript": true,
	"application/toml":       true,
	"application/xml":        true,
	"application/yaml":       true,
	"application/x-sh":       true,
	"application/x-python":   true,
	"application/x-yaml":     true,
	"image/svg+xml":          true,
}

// IsText reports whether a supporting file can be shown as UTF-8 text: its
// media type is a text type and its content is valid UTF-8 with no NUL bytes. Surfaces that
// return file content use it to choose between text and a binary encoding.
func IsText(contentType string, content []byte) bool {
	mediaType, params := parseMediaType(contentType)
	if mediaType == "application/sql" {
		return isSQLText(params, content)
	}
	return isTextMediaType(mediaType) && isUTF8Text(content)
}

// isUTF8Text reports whether content is UTF-8 text. NUL bytes pass UTF-8
// validation but no text file holds them, while BOM-less UTF-16 is full of
// them, so they take the binary fallback.
func isUTF8Text(content []byte) bool {
	return utf8.Valid(content) && bytes.IndexByte(content, 0) < 0
}

// isSQLText reports whether application/sql content is UTF-8 text. RFC 6922
// lets SQL declare its encoding in the MIME charset or in band, so a charset
// other than UTF-8 or US-ASCII is binary, a US-ASCII declaration must hold
// ASCII bytes only, and NUL bytes, which UTF-16 text is full of even when the
// bytes also pass UTF-8 validation, mean the content is not UTF-8 text.
func isSQLText(params map[string]string, content []byte) bool {
	if !isUTF8Text(content) {
		return false
	}
	charset, ok := params["charset"]
	switch {
	case !ok, strings.EqualFold(charset, "utf-8"):
		return true
	case strings.EqualFold(charset, "us-ascii"):
		for _, b := range content {
			if b >= utf8.RuneSelf {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// FitsDeclaredCharset reports whether text bytes can be stored under a
// content type's declared charset: any content when no charset or UTF-8 is
// declared, ASCII bytes under US-ASCII, and nothing under another charset,
// whose readers would decode the bytes differently. Judges and edits use it
// with their own text check so they do not read or rewrite a file that
// readers decode in another encoding.
func FitsDeclaredCharset(contentType string, content []byte) bool {
	_, params := parseMediaType(contentType)
	charset, ok := params["charset"]
	switch {
	case !ok, strings.EqualFold(charset, "utf-8"):
		return true
	case strings.EqualFold(charset, "us-ascii"):
		for _, b := range content {
			if b >= utf8.RuneSelf {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// parseMediaType returns a content type's lowercased media type and its
// parameters. A malformed content type is judged by its media type with any
// parameters removed.
func parseMediaType(contentType string) (string, map[string]string) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType, _, _ = strings.Cut(contentType, ";")
		return strings.ToLower(strings.TrimSpace(mediaType)), nil
	}
	return mediaType, params
}

// isTextMediaType reports whether a media type names text: text/*, a known
// text-based application type, or a +json, +xml or +yaml structured-syntax
// suffix. application/sql is judged with its content by isSQLText.
func isTextMediaType(mediaType string) bool {
	return strings.HasPrefix(mediaType, "text/") ||
		textMediaTypes[mediaType] ||
		strings.HasSuffix(mediaType, "+json") ||
		strings.HasSuffix(mediaType, "+xml") ||
		strings.HasSuffix(mediaType, "+yaml")
}
