// Package jsonyaml rewrites a JSON payload as YAML so text scanners see
// decoded strings: JSON escapes such as \n, \" and \uXXXX become the
// characters they stand for, and multi-line strings become literal blocks.
// Scanners report offsets into the YAML text; RemapSpan moves them back onto
// the original payload.
package jsonyaml

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Reformat tries to parse text as a JSON value and re-emit it as YAML where
// any string containing a newline is written as a literal block scalar (|).
// Object keys keep their source order. The result carries the same content
// without JSON escapes.
//
// Reformat returns text unchanged when it does not parse as a JSON value or
// when YAML encoding fails, so non-JSON payloads are scanned as they are.
// Bytes after the first JSON value (JSON followed by prose) are appended
// verbatim so they are still scanned.
func Reformat(text string) string {
	if text == "" {
		return text
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	node, err := decodeNode(dec, 0)
	if err != nil {
		return text
	}

	// Block YAML indents each nesting level, so deep compact JSON can grow
	// far past its size. Stop at a budget and keep the source text.
	buf := &budgetWriter{Buffer: bytes.Buffer{}, limit: maxGrowth*len(text) + minBudget}
	enc := yaml.NewEncoder(buf)
	enc.SetIndent(2)
	if err := enc.Encode(node); err != nil {
		return text
	}
	if err := enc.Close(); err != nil {
		return text
	}
	return buf.String() + text[dec.InputOffset():]
}

// RemapSpan moves the span of match, found at start in scanned (the output of
// Reformat), onto source. To remap several findings of one document, use a
// Remapper, which parses source once.
func RemapSpan(source, scanned, match string, start int) (int, int, bool) {
	return NewRemapper(source, scanned).Span(match, start)
}

// Remapper moves spans found in scanned (the output of Reformat) back onto
// source. It counts each match once and parses source at most once, so the
// findings of one document share that work.
type Remapper struct {
	source, scanned string
	occurrences     map[string]occurrences
	tokens          []sourceToken
	parsed, parseOK bool
	// walks counts the source parses, so tests can check they are shared.
	walks int
}

// occurrences is where each occurrence of one match sits in source, in the
// order of scanned: an offset, or -1 for a copy that spans a JSON escape.
// ok is false when the occurrences cannot be paired at all.
type occurrences struct {
	spans []int
	ok    bool
}

// sourceToken is one JSON token of source, or the text after the JSON value:
// its raw text, where that starts in source, and its decoded value.
type sourceToken struct {
	raw     string
	start   int
	decoded string
}

// NewRemapper returns a Remapper for one source text and its Reformat output.
func NewRemapper(source, scanned string) *Remapper {
	return &Remapper{
		source: source, scanned: scanned, occurrences: map[string]occurrences{},
		tokens: nil, parsed: false, parseOK: false, walks: 0,
	}
}

// Span moves the span of match, found at start in scanned, onto source. It
// matches the same occurrence of match, which relies on Reformat keeping
// source key order. It reports false when match is empty, when start is out
// of range, or when the occurrence has no intact copy in source (it spans a
// JSON escape).
//
// When every occurrence is intact in source, the nth occurrence in scanned is
// the nth in source. Otherwise each JSON token is checked on its own, so an
// escaped copy of a value does not hide an intact copy elsewhere.
func (r *Remapper) Span(match string, start int) (int, int, bool) {
	if match == "" || start < 0 || start > len(r.scanned) {
		return 0, 0, false
	}
	occ, seen := r.occurrences[match]
	if !seen {
		occ = r.find(match)
		r.occurrences[match] = occ
	}
	nth := strings.Count(r.scanned[:start], match)
	if !occ.ok || nth >= len(occ.spans) || occ.spans[nth] < 0 {
		return 0, 0, false
	}
	return occ.spans[nth], occ.spans[nth] + len(match), true
}

func (r *Remapper) find(match string) occurrences {
	want := strings.Count(r.scanned, match)
	if strings.Count(r.source, match) == want {
		return occurrences{spans: allIndexes(r.source, match, 0), ok: true}
	}
	if !r.parsed {
		r.parsed = true
		r.walks++
		r.tokens, r.parseOK = tokenize(r.source)
	}
	if !r.parseOK {
		return occurrences{spans: nil, ok: false}
	}
	var spans []int
	for _, t := range r.tokens {
		n := strings.Count(t.decoded, match)
		if n == 0 {
			continue
		}
		if strings.Count(t.raw, match) != n {
			for range n {
				spans = append(spans, -1)
			}
			continue
		}
		spans = append(spans, allIndexes(t.raw, match, t.start)...)
	}
	return occurrences{spans: spans, ok: len(spans) == want}
}

// allIndexes returns the offsets of every occurrence of match in s, plus base.
func allIndexes(s, match string, base int) []int {
	var out []int
	for from := 0; ; {
		idx := strings.Index(s[from:], match)
		if idx < 0 {
			return out
		}
		out = append(out, base+from+idx)
		from += idx + len(match)
	}
}

// tokenize splits source into its string and number tokens and the text after
// the JSON value. It reports false when source does not parse as JSON.
func tokenize(source string) ([]sourceToken, bool) {
	dec := json.NewDecoder(strings.NewReader(source))
	dec.UseNumber()
	var tokens []sourceToken
	for depth := 0; ; {
		before := int(dec.InputOffset())
		tok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		after := int(dec.InputOffset())
		raw := strings.TrimLeft(source[before:after], " \t\r\n,:")
		rawStart := after - len(raw)
		switch x := tok.(type) {
		case string:
			tokens = append(tokens, sourceToken{raw: raw, start: rawStart, decoded: x})
		case json.Number:
			tokens = append(tokens, sourceToken{raw: raw, start: rawStart, decoded: x.String()})
		case json.Delim:
			if x == '{' || x == '[' {
				depth++
			} else {
				depth--
			}
		}
		if depth == 0 {
			tail := int(dec.InputOffset())
			return append(tokens, sourceToken{raw: source[tail:], start: tail, decoded: source[tail:]}), true
		}
	}
}

// maxNestingDepth bounds recursion on hostile input, matching the limit
// encoding/json enforces when decoding into a value.
const maxNestingDepth = 10000

// maxGrowth and minBudget bound Reformat's output to maxGrowth times the
// input size plus minBudget bytes.
const (
	maxGrowth = 4
	minBudget = 64 << 10
)

var errOverBudget = errors.New("yaml output over budget")

// budgetWriter is a buffer that refuses writes past limit bytes.
type budgetWriter struct {
	bytes.Buffer
	limit int
}

func (w *budgetWriter) Write(p []byte) (int, error) {
	if w.Len()+len(p) > w.limit {
		return 0, errOverBudget
	}
	n, err := w.Buffer.Write(p)
	if err != nil {
		return n, fmt.Errorf("buffer yaml: %w", err)
	}
	return n, nil
}

// decodeNode reads one JSON value from the token stream, keeping object keys
// in source order so values appear in the order of the source.
func decodeNode(dec *json.Decoder, depth int) (*yaml.Node, error) {
	if depth > maxNestingDepth {
		return nil, errors.New("json nesting too deep")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("read json token: %w", err)
	}
	switch x := tok.(type) {
	case nil:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	case bool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(x)}, nil
	case json.Number:
		return &yaml.Node{Kind: yaml.ScalarNode, Value: x.String()}, nil
	case string:
		return stringNode(x), nil
	case json.Delim:
		// Token rejects stray closers, so x opens an object or an array.
		isObject := x == '{'
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		if isObject {
			n.Kind, n.Tag = yaml.MappingNode, "!!map"
		}
		for dec.More() {
			if isObject {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, fmt.Errorf("read json key: %w", err)
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, fmt.Errorf("unexpected json key %T", keyTok)
				}
				n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key})
			}
			child, err := decodeNode(dec, depth+1)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, child)
		}
		if _, err := dec.Token(); err != nil {
			return nil, fmt.Errorf("read json closer: %w", err)
		}
		return n, nil
	}
	return nil, fmt.Errorf("unexpected json token %T", tok)
}

func stringNode(s string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
	if strings.Contains(s, "\n") {
		n.Style = yaml.LiteralStyle
	}
	return n
}
