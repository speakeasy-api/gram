package serialization

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
)

// ErrInvalidPathParameter reports a path parameter value that cannot be
// represented as a safe path segment.
var ErrInvalidPathParameter = errors.New("invalid path parameter")

// maxPercentDecodePasses bounds iterative percent-decoding when inspecting a
// parameter value for encoded dot segments so nested encodings finish in
// bounded work.
const maxPercentDecodePasses = 5

// ValidatePathSegment verifies that s contains no "." or ".." path segment
// when split on "/" or "\", either literally or after repeated decoding of
// valid percent escapes. If decoding does not stabilize within
// maxPercentDecodePasses, the value is rejected as invalid.
func ValidatePathSegment(s string) error {
	cur := s
	for range maxPercentDecodePasses {
		if hasLiteralDotSegment(cur) {
			return fmt.Errorf("%w: dot segment is not allowed", ErrInvalidPathParameter)
		}

		next := decodeValidPercentEscapes(cur)
		if next == cur {
			return nil
		}
		cur = next
	}

	if hasLiteralDotSegment(cur) {
		return fmt.Errorf("%w: dot segment is not allowed", ErrInvalidPathParameter)
	}
	if decodeValidPercentEscapes(cur) != cur {
		return fmt.Errorf("%w: nested percent encoding exceeds validation limit", ErrInvalidPathParameter)
	}

	return nil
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

func encodePathValue(raw string) (string, error) {
	if err := ValidatePathSegment(raw); err != nil {
		return "", err
	}
	return escapeRFC6570Simple(raw), nil
}

// escapeRFC6570Simple percent-encodes every byte outside the RFC 3986
// unreserved set (ALPHA / DIGIT / "-" / "." / "_" / "~"), matching OpenAPI
// simple-style expansion (RFC 6570 section 3.2.2) so parameter values cannot
// collide with literal route or collection delimiters.
func escapeRFC6570Simple(s string) string {
	const upperHex = "0123456789ABCDEF"

	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isRFC3986Unreserved(c) {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upperHex[c>>4])
		b.WriteByte(upperHex[c&0x0f])
	}
	return b.String()
}

func isRFC3986Unreserved(c byte) bool {
	return ('a' <= c && c <= 'z') ||
		('A' <= c && c <= 'Z') ||
		('0' <= c && c <= '9') ||
		c == '-' || c == '.' || c == '_' || c == '~'
}

// parseSimpleParams parses path parameters and headers using simple style encoding.
// When encode is non-nil, each component value is validated and transformed
// before delimiters are joined.
func parseSimpleParams(
	parentName string,
	objType reflect.Type,
	objValue reflect.Value,
	explode bool,
	encode func(string) (string, error),
) (map[string]string, error) {
	pathParams := make(map[string]string)

	if isNil(objType, objValue) {
		return nil, nil
	}

	if objType.Kind() == reflect.Pointer {
		objType = objType.Elem()
		objValue = objValue.Elem()
	}

	transform := func(s string) (string, error) {
		if encode == nil {
			return s, nil
		}
		return encode(s)
	}

	switch objType.Kind() {
	case reflect.Array, reflect.Slice:
		if objValue.Len() == 0 {
			return nil, nil
		}
		var ppVals []string
		for i := range objValue.Len() {
			val, err := transform(valToString(objValue.Index(i).Interface()))
			if err != nil {
				return nil, err
			}
			ppVals = append(ppVals, val)
		}
		pathParams[parentName] = strings.Join(ppVals, ",")
	case reflect.Map:
		if objValue.Len() == 0 {
			return nil, nil
		}
		var ppVals []string
		objMap := objValue.MapRange()
		for objMap.Next() {
			key, err := transform(objMap.Key().String())
			if err != nil {
				return nil, err
			}
			val, err := transform(valToString(objMap.Value().Interface()))
			if err != nil {
				return nil, err
			}
			if explode {
				ppVals = append(ppVals, fmt.Sprintf("%s=%s", key, val))
			} else {
				ppVals = append(ppVals, fmt.Sprintf("%s,%s", key, val))
			}
		}
		pathParams[parentName] = strings.Join(ppVals, ",")
	case reflect.Struct:
		var ppVals []string
		for i := range objType.NumField() {
			fieldType := objType.Field(i)
			valType := objValue.Field(i)

			if isNil(fieldType.Type, valType) {
				continue
			}

			if fieldType.Type.Kind() == reflect.Pointer {
				valType = valType.Elem()
			}

			fieldName, err := transform(fieldType.Name)
			if err != nil {
				return nil, err
			}
			val, err := transform(valToString(valType.Interface()))
			if err != nil {
				return nil, err
			}
			if explode {
				ppVals = append(ppVals, fmt.Sprintf("%s=%s", fieldName, val))
			} else {
				ppVals = append(ppVals, fmt.Sprintf("%s,%s", fieldName, val))
			}
		}
		pathParams[parentName] = strings.Join(ppVals, ",")
	default:
		val, err := transform(valToString(objValue.Interface()))
		if err != nil {
			return nil, err
		}
		pathParams[parentName] = val
	}

	return pathParams, nil
}
