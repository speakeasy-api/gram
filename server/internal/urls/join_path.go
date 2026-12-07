package urls

import (
	"errors"
	"fmt"
	"net/url"
	"path"
	"strings"
)

var (
	// ErrInvalidPathSegment reports an empty path segment, a literal or
	// percent-encoded dot segment, or percent encoding nested past the
	// validation bound.
	ErrInvalidPathSegment = errors.New("invalid URL path segment")

	// ErrPathOutsideBase reports a joined URL whose origin, query, fragment,
	// or normalized path does not remain under the base URL.
	ErrPathOutsideBase = errors.New("joined URL path escapes base URL")
)

// maxPercentDecodePasses bounds iterative percent-decoding when inspecting a
// segment for encoded dot segments so nested encodings finish in bounded work.
const maxPercentDecodePasses = 5

// ValidatePathSegment verifies that segment is non-empty and contains no "." or
// ".." segment when split on "/" or "\", either literally or after repeated
// decoding of valid percent escapes.
func ValidatePathSegment(segment string) error {
	if segment == "" {
		return fmt.Errorf("%w: empty segment", ErrInvalidPathSegment)
	}

	cur := segment
	for range maxPercentDecodePasses {
		if hasLiteralDotSegment(cur) {
			return fmt.Errorf("%w: dot segment is not allowed", ErrInvalidPathSegment)
		}

		next := decodeValidPercentEscapes(cur)
		if next == cur {
			return nil
		}
		cur = next
	}

	if hasLiteralDotSegment(cur) {
		return fmt.Errorf("%w: dot segment is not allowed", ErrInvalidPathSegment)
	}
	if decodeValidPercentEscapes(cur) != cur {
		return fmt.Errorf("%w: nested percent encoding exceeds validation limit", ErrInvalidPathSegment)
	}

	return nil
}

// SplitRelativePath splits a slash-separated relative path (such as a
// repository file path) into individual path segments, keeping "/" as the
// segment separator while refusing empty segments, backslashes, and dot
// segments.
func SplitRelativePath(relPath string) ([]string, error) {
	if relPath == "" {
		return nil, fmt.Errorf("%w: empty relative path", ErrInvalidPathSegment)
	}
	if strings.ContainsRune(relPath, '\\') {
		return nil, fmt.Errorf("%w: backslash is not allowed in relative path", ErrInvalidPathSegment)
	}

	parts := strings.Split(relPath, "/")
	for _, part := range parts {
		if err := ValidatePathSegment(part); err != nil {
			return nil, err
		}
	}

	return parts, nil
}

// JoinPath parses baseURL and joins untrusted path segments under it. Each
// segment is validated with ValidatePathSegment, escaped with url.PathEscape,
// and checked to stay under baseURL's origin, query, fragment, and base path.
func JoinPath(baseURL string, segments ...string) (*url.URL, error) {
	base, err := url.Parse(baseURL)
	if err != nil {
		return nil, fmt.Errorf("parse base url: %w", err)
	}

	return JoinURLPath(base, segments...)
}

// JoinURLPath joins untrusted path segments under base without mutating base.
// Each segment is validated with ValidatePathSegment, escaped with
// url.PathEscape, and checked to stay under base's origin, query, fragment, and
// base path.
func JoinURLPath(base *url.URL, segments ...string) (*url.URL, error) {
	if base == nil || base.Scheme == "" || base.Host == "" || base.Opaque != "" {
		return nil, fmt.Errorf("join url path: base url must have scheme and host")
	}

	escaped := make([]string, len(segments))
	for i, seg := range segments {
		if err := ValidatePathSegment(seg); err != nil {
			return nil, err
		}
		escaped[i] = url.PathEscape(seg)
	}

	baseCopy := *base
	if baseCopy.Path == "" && baseCopy.RawPath == "" && len(escaped) > 0 {
		baseCopy.Path = "/"
	}

	joined := baseCopy.JoinPath(escaped...)
	if joined.Scheme != base.Scheme ||
		joined.Host != base.Host ||
		!sameUserinfo(base.User, joined.User) ||
		joined.RawQuery != base.RawQuery ||
		joined.Fragment != base.Fragment ||
		!pathWithinBase(base.Path, joined.Path) ||
		!pathWithinBase(base.EscapedPath(), joined.EscapedPath()) {
		return nil, ErrPathOutsideBase
	}

	return joined, nil
}

func sameUserinfo(a, b *url.Userinfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.String() == b.String()
}

func pathWithinBase(basePath, targetPath string) bool {
	cleanBase := path.Clean("/" + basePath)
	cleanTarget := path.Clean("/" + targetPath)
	if cleanBase == "/" {
		return strings.HasPrefix(cleanTarget, "/")
	}
	return cleanTarget == cleanBase || strings.HasPrefix(cleanTarget, cleanBase+"/")
}

func hasLiteralDotSegment(s string) bool {
	for seg := range strings.FieldsFuncSeq(s, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func decodeValidPercentEscapes(s string) string {
	if !strings.ContainsRune(s, '%') {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			hi, okHi := fromHex(s[i+1])
			lo, okLo := fromHex(s[i+2])
			if okHi && okLo {
				b.WriteByte(hi<<4 | lo)
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func fromHex(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	default:
		return 0, false
	}
}
