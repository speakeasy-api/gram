package serialization

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestValidatePathSegment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		input     string
		wantError bool
	}{
		{name: "plain identifier", input: "user-123", wantError: false},
		{name: "dotted identifier", input: "user.name", wantError: false},
		{name: "double dot inside identifier", input: "a..b", wantError: false},
		{name: "leading dot identifier", input: ".hidden", wantError: false},
		{name: "slash without dot segment", input: "group/project", wantError: false},
		{name: "bare percent sign", input: "100%", wantError: false},
		{name: "encoded space", input: "hello%20world", wantError: false},
		{name: "single dot", input: ".", wantError: true},
		{name: "double dot", input: "..", wantError: true},
		{name: "parent segment with slash", input: "../admin", wantError: true},
		{name: "nested parent segment", input: "a/../b", wantError: true},
		{name: "backslash parent segment", input: `..\admin`, wantError: true},
		{name: "encoded double dot", input: "%2e%2e", wantError: true},
		{name: "encoded single dot", input: "%2e", wantError: true},
		{name: "uppercase encoded double dot", input: "%2E%2E/admin", wantError: true},
		{name: "encoded dot and slash", input: "%2e%2e%2fadmin", wantError: true},
		{name: "encoded dot and backslash", input: "%2e%2e%5cadmin", wantError: true},
		{name: "double encoded dot segment", input: "%252e%252e", wantError: true},
		{name: "encoded dot with invalid escape", input: "%2e%2e%2f%ZZ", wantError: true},
		{name: "deeply nested encoded dot segment beyond pass limit", input: "%25252525252e%25252525252e", wantError: true},
		{name: "deeply nested percent encoding beyond pass limit", input: "%25252525252520", wantError: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidatePathSegment(tt.input)
			if tt.wantError {
				require.ErrorIs(t, err, ErrInvalidPathParameter)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestParsePathParameter(t *testing.T) {
	t.Parallel()

	t.Run("escapes scalar special characters", func(t *testing.T) {
		t.Parallel()

		logger := testenv.NewLogger(t)
		got, err := ParsePathParameter(t.Context(), logger, "id", reflect.TypeFor[string](), reflect.ValueOf("a/b?c=1#d:e {f}"), nil)
		require.NoError(t, err)
		require.Equal(t, map[string]string{"id": "a%2Fb%3Fc%3D1%23d%3Ae%20%7Bf%7D"}, got)
	})

	t.Run("preserves simple style slice delimiters", func(t *testing.T) {
		t.Parallel()

		logger := testenv.NewLogger(t)
		val := []string{"one/two", "three,four"}
		got, err := ParsePathParameter(t.Context(), logger, "ids", reflect.TypeOf(val), reflect.ValueOf(val), nil)
		require.NoError(t, err)
		require.Equal(t, map[string]string{"ids": "one%2Ftwo,three%2Cfour"}, got)
	})

	t.Run("escapes equals sign in exploded object key and value", func(t *testing.T) {
		t.Parallel()

		logger := testenv.NewLogger(t)
		val := map[string]string{"display=name": "a=b"}
		got, err := ParsePathParameter(t.Context(), logger, "filter", reflect.TypeOf(val), reflect.ValueOf(val), &HTTPParameter{
			Name:            "filter",
			Style:           "simple",
			Explode:         new(true),
			AllowEmptyValue: false,
		})
		require.NoError(t, err)
		require.Equal(t, map[string]string{"filter": "display%3Dname=a%3Db"}, got)
	})

	t.Run("rejects dot segment in slice element", func(t *testing.T) {
		t.Parallel()

		logger := testenv.NewLogger(t)
		val := []string{"ok", "../bad"}
		_, err := ParsePathParameter(t.Context(), logger, "ids", reflect.TypeOf(val), reflect.ValueOf(val), nil)
		require.ErrorIs(t, err, ErrInvalidPathParameter)
	})

	t.Run("rejects dot segment in map value", func(t *testing.T) {
		t.Parallel()

		logger := testenv.NewLogger(t)
		val := map[string]string{"k": "%2e%2e"}
		_, err := ParsePathParameter(t.Context(), logger, "filter", reflect.TypeOf(val), reflect.ValueOf(val), &HTTPParameter{
			Name:            "filter",
			Style:           "simple",
			Explode:         new(true),
			AllowEmptyValue: false,
		})
		require.ErrorIs(t, err, ErrInvalidPathParameter)
	})

	t.Run("header serialization remains unescaped", func(t *testing.T) {
		t.Parallel()

		logger := testenv.NewLogger(t)
		got := ParsePathAndHeaderParameter(t.Context(), logger, "Authorization", reflect.TypeFor[string](), reflect.ValueOf("Bearer a/b?c"), nil)
		require.Equal(t, map[string]string{"Authorization": "Bearer a/b?c"}, got)

		obj := map[string]string{"display=name": "sample"}
		gotObj := ParsePathAndHeaderParameter(t.Context(), logger, "X-Filter", reflect.TypeOf(obj), reflect.ValueOf(obj), &HTTPParameter{
			Name:            "X-Filter",
			Style:           "simple",
			Explode:         new(true),
			AllowEmptyValue: false,
		})
		require.Equal(t, map[string]string{"X-Filter": "display=name=sample"}, gotObj)
	})
}
