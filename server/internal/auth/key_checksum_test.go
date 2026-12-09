package auth

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/speakeasy-api/gram/server/internal/attr"
)

func TestGenerateAPIKeyMaterialAddsChecksum(t *testing.T) {
	t.Parallel()

	for _, env := range []string{"prod", "dev", "local"} {
		prefix := APIKeyPrefix(env)
		plaintext, keyHash, displayPrefix, err := GenerateAPIKeyMaterial(prefix)
		require.NoError(t, err)

		require.Len(t, plaintext, len(prefix)+apiKeyRandomHexLen+apiKeyChecksumHexLen)
		require.Regexp(t, "^(?:"+APIKeyPattern+")$", plaintext, "the pattern we register with secret scanners matches new keys")
		require.Equal(t, APIKeyShapeChecksummed, ClassifyAPIKeyShape(plaintext))
		require.True(t, HasValidAPIKeyChecksum(plaintext))

		wantHash, err := GetAPIKeyHash(plaintext)
		require.NoError(t, err)
		require.Equal(t, wantHash, keyHash, "the hash covers the whole key, checksum included")
		require.Equal(t, plaintext[:len(prefix)+5], displayPrefix, "display prefix is still prefix + 5 random characters")
	}
}

func TestAPIKeyChecksumKnownVector(t *testing.T) {
	t.Parallel()

	// Pins the algorithm: CRC32 (IEEE) of prefix + random part, 8 lowercase hex.
	body := "gram_live_" + strings.Repeat("0123456789abcdef", 4)
	require.Equal(t, "bc2f6735", apiKeyChecksum(body))
	require.True(t, HasValidAPIKeyChecksum(body+"bc2f6735"))
}

func TestHasValidAPIKeyChecksumRejectsAnySingleCharChange(t *testing.T) {
	t.Parallel()

	prefix := APIKeyPrefix("prod")
	plaintext, _, _, err := GenerateAPIKeyMaterial(prefix)
	require.NoError(t, err)

	for i := len(prefix); i < len(plaintext); i++ {
		replacement := byte('0')
		if plaintext[i] == '0' {
			replacement = '1'
		}
		changed := plaintext[:i] + string(replacement) + plaintext[i+1:]
		require.Equal(t, APIKeyShapeChecksummed, ClassifyAPIKeyShape(changed))
		require.False(t, HasValidAPIKeyChecksum(changed), "changing position %d must break the checksum", i)
	}
}

func TestClassifyAPIKeyShape(t *testing.T) {
	t.Parallel()

	random := strings.Repeat("ab", 32)
	tests := []struct {
		name string
		key  string
		want APIKeyShape
	}{
		{name: "legacy live", key: "gram_live_" + random, want: APIKeyShapeLegacy},
		{name: "legacy test", key: "gram_test_" + random, want: APIKeyShapeLegacy},
		{name: "legacy local", key: "gram_local_" + random, want: APIKeyShapeLegacy},
		{name: "checksummed", key: "gram_live_" + random + "deadbeef", want: APIKeyShapeChecksummed},
		{name: "uppercase hex", key: "gram_live_" + strings.ToUpper(random), want: APIKeyShapeUnknown},
		{name: "too short", key: "gram_live_" + random[:63], want: APIKeyShapeUnknown},
		{name: "between shapes", key: "gram_live_" + random + "abc", want: APIKeyShapeUnknown},
		{name: "too long", key: "gram_live_" + random + "deadbeef0", want: APIKeyShapeUnknown},
		{name: "unknown prefix", key: "gram_tunnel_" + random, want: APIKeyShapeUnknown},
		{name: "no prefix", key: random, want: APIKeyShapeUnknown},
		{name: "uuid body", key: "gram_local_0b6c3a5e-3f0e-4d7c-9a51-2f3c4d5e6f70", want: APIKeyShapeUnknown},
		{name: "empty", key: "", want: APIKeyShapeUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, ClassifyAPIKeyShape(tt.key))
			if tt.want != APIKeyShapeChecksummed {
				require.False(t, HasValidAPIKeyChecksum(tt.key))
			}
		})
	}
}

func TestFindAPIKeyMatchesWholeKeysOnly(t *testing.T) {
	t.Parallel()

	checksummed, _, _, err := GenerateAPIKeyMaterial(APIKeyPrefix("prod"))
	require.NoError(t, err)
	legacy := "gram_test_" + strings.Repeat("0123456789abcdef", 4)

	for _, key := range []string{checksummed, legacy} {
		for name, text := range map[string]string{
			"alone":           key,
			"in quotes":       `"` + key + `"`,
			"env line":        "GRAM_API_KEY=" + key + "\n",
			"uppercase after": key + "G",
			// No pre-match boundary: text glued in front still holds the key.
			"glued in front": "%3D" + key,
		} {
			found, ok := FindAPIKey(text)
			require.True(t, ok, name)
			require.Equal(t, key, found, name)
		}
	}

	// A longer hex run is not a key, so it must not give a cut-off match.
	for name, text := range map[string]string{
		"legacy plus one hex":      legacy + "a",
		"legacy plus four hex":     legacy + "abcd",
		"checksummed plus one hex": checksummed + "0",
		"long hex run":             "gram_live_" + strings.Repeat("ab", 50),
	} {
		found, ok := FindAPIKey(text)
		require.False(t, ok, "%s matched %q", name, found)
	}
}

func TestAPIKeyMetricsRecordShapeOnly(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { require.NoError(t, provider.Shutdown(context.Background())) })
	instruments := newAPIKeyInstruments(provider.Meter("test"))

	checksummed, _, _, err := GenerateAPIKeyMaterial(APIKeyPrefix("prod"))
	require.NoError(t, err)
	instruments.recordAuthenticated(ctx, checksummed)
	instruments.recordAuthenticated(ctx, checksummed)
	instruments.recordAuthenticated(ctx, "gram_live_"+strings.Repeat("0123456789abcdef", 4))
	instruments.recordChecksumMismatch(ctx)

	var metrics metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(ctx, &metrics))
	byShape := map[string]int64{}
	var mismatches int64
	for _, scope := range metrics.ScopeMetrics {
		for _, m := range scope.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, point := range sum.DataPoints {
				switch m.Name {
				case meterAPIKeyAuthenticated:
					require.Equal(t, 1, point.Attributes.Len(), "only the shape, never key material")
					shape, _ := point.Attributes.Value(attr.APIKeyShapeKey)
					byShape[shape.AsString()] += point.Value
				case meterAPIKeyChecksumMismatches:
					require.Equal(t, 0, point.Attributes.Len())
					mismatches += point.Value
				}
			}
		}
	}
	require.Equal(t, map[string]int64{"checksummed": 2, "legacy": 1}, byShape)
	require.Equal(t, int64(1), mismatches)
}
