package plugins

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// quoteBash returns a single-quoted POSIX shell literal representing s.
// Inside single quotes bash performs no parameter, command, arithmetic, or
// backslash expansion; embedded single quotes are encoded as '\”.
func quoteBash(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// bashCommentText flattens s onto a single line for inclusion in a bash `#`
// comment so embedded line breaks cannot start a new shell command.
func bashCommentText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}

// quotePowerShell returns a PowerShell expression representing s with no
// variable or escape interpolation. Plain strings use single-quoted literals
// with single quotes doubled (”); strings containing line breaks, NUL bytes,
// or Unicode smart single quotes (which PowerShell's lexer treats as single
// quote delimiters) concatenate single-quoted runs with explicit [char] values
// inside a parenthesized string expression.
func quotePowerShell(s string) string {
	if !strings.ContainsFunc(s, needsPowerShellCharConcat) {
		return "'" + strings.ReplaceAll(s, "'", "''") + "'"
	}

	var parts []string
	var chunk strings.Builder
	flushChunk := func() {
		if chunk.Len() == 0 {
			return
		}
		parts = append(parts, "'"+strings.ReplaceAll(chunk.String(), "'", "''")+"'")
		chunk.Reset()
	}

	for _, r := range s {
		if needsPowerShellCharConcat(r) {
			flushChunk()
			// Prefix with an empty string when the first element is a [char]
			// so PowerShell's + operator performs string concatenation rather
			// than integer addition.
			if len(parts) == 0 {
				parts = append(parts, "''")
			}
			parts = append(parts, fmt.Sprintf("[char]0x%04X", r))
			continue
		}
		chunk.WriteRune(r)
	}
	flushChunk()

	return "(" + strings.Join(parts, " + ") + ")"
}

// needsPowerShellCharConcat reports whether r must be emitted as a PowerShell
// [char] literal rather than inline inside single quotes: CR/LF/NUL keep
// generated statements single-line and CRLF-safe, and U+2018..U+201B are
// recognized as single-quote delimiters by PowerShell's tokenizer.
func needsPowerShellCharConcat(r rune) bool {
	switch r {
	case '\r', '\n', '\x00', '\u2018', '\u2019', '\u201a', '\u201b':
		return true
	default:
		return false
	}
}

// quotePython returns a double-quoted single-line Python 3 string literal
// representing s. It encodes via JSON with HTML escaping off: every JSON string
// escape (\\, \", \n, \r, \t, \uXXXX) is a valid Python 3 escape, and all
// newlines are escaped so the literal cannot terminate a surrounding heredoc.
func quotePython(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}
