package gitleaks_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/server/internal/scanners"
	"github.com/speakeasy-api/gram/server/internal/scanners/gitleaks"
)

// Synthetic values only. randomKey and figmaLikeKey avoid dictionary words and
// sequential runs so entropy and shape decide the outcome.
const (
	randomKey    = "Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRtYuIo"
	figmaLikeKey = "aB3dE5fG7hJ9kL1mN3pQ5r"
	uuidValue    = "3f2a9c4e-8b1d-4e6f-a2c7-5d9e0b3f7a18"
	hex24Value   = "5b8e3c1f9a2d4e7b6c0f1a3d"
	ulidValue    = "01JH8Q3ZK7M2V9X4C6B1N5T8RW"
)

func TestGenericAPIKey_IgnoresIdentifiers(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"figma file key":             `{"fileKey": "` + figmaLikeKey + `", "nodeId": "12:34"}`,
		"snake file key":             `{"file_key": "` + randomKey + `"}`,
		"jira issue key":             `{"issueKey": "` + figmaLikeKey + `"}`,
		"project key":                `{"projectKey": "` + randomKey + `"}`,
		"bare key":                   `key: ` + randomKey,
		"id key":                     `id_key: ` + randomKey,
		"primary key":                `primary_key: ` + randomKey,
		"bare token":                 `{"token": "` + randomKey + `"}`,
		"paging cursor":              `{"nextPageToken": "` + randomKey + `"}`,
		"page token param":           `page_token=` + randomKey + `&limit=50`,
		"session token":              `{"sessionToken": "` + randomKey + `"}`,
		"idempotency key":            `{"idempotencyKey": "` + randomKey + `"}`,
		"secret id":                  `{"secretId": "` + randomKey + `"}`,
		"api key id":                 `{"apiKeyId": "` + randomKey + `"}`,
		"uuid under api key":         `{"api_key": "` + uuidValue + `"}`,
		"hex id under secret":        `{"secret": "` + hex24Value + `"}`,
		"ulid under token":           `{"access_token": "` + ulidValue + `"}`,
		"numeric under password":     `password: 4815162342108`,
		"word under secret":          `{"client_secret": "replace-me-with-your-secret"}`,
		"placeholder api key":        "X-Api-Key: SYSTEM-API-KEY-s3cr3t",
		"placeholder secret":         `client_secret=SYSTEM-CLIENT-SECRET-42&grant_type=client_credentials`,
		"example password":           `{"password": "example-Passw0rd-123"}`,
		"truncated uuid":             `GET /v1/auth/validate?access_token=3f2a9c4e-8b1d-4e6f-a2c7-5	403`,
		"docs placeholder":           `{"access_token": "acme_sandbox_tok_abc123...", "token_type": "Bearer"}`,
		"posthog project token":      `api_token: phc_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoAb1`,
		"stripe publishable key":     `apiKey=pk_live_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRt&x=1`,
		"intercom ios sdk key":       `INTERCOM_IOS_API_KEY = ios_sdk-0f78fa9c1d2e3b4a5f6e7d8c9b0a1f2e3d4c5b6a`,
		"kubernetes secret name":     `{"credentials_secret": "app-ingress-3f2a9c4e8b1d7a6c5e4f-creds"}`,
		"secret manager path":        `{"secret": "projects/demo-proj-42/secrets/db-password/versions/7"}`,
		"diagram key":                `{"diagramKey": "` + randomKey + `"}`,
		"secrets manager arn":        `{"SecretArn": "arn:aws:secretsmanager:us-east-1:123456789012:secret:Zq8Lr2Vx6Tn4Mb7Kc1Hd9-AbC12x"}`,
		"lowercase ulid":             `{"access_token": "` + strings.ToLower(ulidValue) + `"}`,
		"stripe demo key":            "Authorization: Bearer sk_test_DEMO_KEY_Zq8Lr2Vx6Tn4Mb7Kc1Hd9F",
		"github demo token":          "api_key: ghp_DEMO_TOKEN_Zq8Lr2Vx6Tn4Mb7Kc1Hd9F",
		"aws access key id":          "api_key: " + fakeAccessKeyID,
		"grep for a secret":          `a=$(grep '^INTERNAL_API_SECRET=' app.env.before-3f2a9c4.bak | cut -d= -f2-)`,
		"variable name as value":     "PORTAL2_INTERNAL_API_TOKEN = portal2_internal_api_token",
		"variable name in json":      `{"env":"A=1\nPORTAL2_INTERNAL_API_TOKEN = portal2_internal_api_token\nB=2"}`,
		"variable name on two lines": "PORTAL2_INTERNAL_API_TOKEN\n= portal2_internal_api_token",
		"empty assignment":           "API_KEY=\n  " + randomKey,
		"uuid cut at separator":      "api_key: 3f2a9c4e-8b1d-4e6f-a2c7-",
		"counting digits":            "MESSENGER_SECRET_KEY=0123456789abcdefZq8L",
		"counting letters":           "Authorization: Bearer pub_abcdef123456Zq8Lr2Vx6T",
		"two-part jwt":               `{"access_token": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0"}`,
		"short-signature jwt":        `refreshToken: 'eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.t4mper3d9'`,
		"env reference":              "api_key: process.env.STRIPE_KEY_2",
		"ccm19 widget key":           "[GET] https://5f3c395.ccm19.de/widget?apiKey=" + randomKey + "&domain=x",
		"datadog client token":       "https://browser-intake-datadoghq.com/api/v2/logs?dd-api-key=" + randomKey + "&dd-evp-origin=browser",
		"datadog token in json":      `{"h":"reporting-endpoints: dd=\"https:\/\/browser-intake-us5-datadoghq.com\/api\/v2\/logs?dd-api-key=` + randomKey + `\u0026x=1\""}`,
		"zapier template link":       `{"t":"\"https://zapier.com/templates/details/order-events-to-orders-1a0c02?secret=` + randomKey + `\""}`,
		"tracking pixel key":         "Content-Type: text/html\r\n<img src=3D\"https://mail.example.test/v1/tracking/4ce\r\n6899e2ef4.gif?app_apikey=" + randomKey + "\r\nXSX",
		"variable name after diff +": `{"diff":"+A=1\n+PORTAL2_INTERNAL_API_TOKEN = portal2_internal_api_token\n"}`,
		"commented variable name":    "#PORTAL2_INTERNAL_API_TOKEN=portal2_internal_api_token",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.False(t, ruleSet(t, content)[gitleaks.GenericAPIKeyRuleID], "flagged %q", content)
		})
	}
}

func TestGenericAPIKey_FlagsCredentialFields(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"json api key":                 `{"api_key": "` + randomKey + `"}`,
		"camel api key":                `{"apiKey": "` + figmaLikeKey + `"}`,
		"header api key":               "X-API-Key: " + randomKey,
		"env api key":                  `OPENAI_API_KEY=` + randomKey,
		"access token":                 `{"access_token": "` + randomKey + `"}`,
		"client secret":                `client_secret: ` + randomKey,
		"password":                     `{"password": "` + randomKey + `"}`,
		"aws secret key":               `SecretAccessKey: ` + randomKey,
		"speakeasy key header":         "Gram-Key: " + randomKey,
		"speakeasy ai key":             "Speakeasy-AI-Key: " + randomKey,
		"prefixed gram key":            "MY_GRAM_KEY=" + randomKey,
		"escaped quote end":            `{"note":"send \"Authorization: Bearer ` + randomKey + `\" with each call"}`,
		"posthog personal key":         `api_key: phx_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRtYuIo`,
		"stripe-like secret":           `api_key: pk_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRt`,
		"phc prefix password":          `password: phc_Zq8Lr2Vx6Tn4-Mb7Kc1Hd9Fs3`,
		"bearer header":                "Authorization: Bearer " + randomKey,
		"query string secret":          `https://example.test/cb?client_secret=` + randomKey + `&state=ok`,
		"npm key in a query":           `https://registry.example.test/?api_token=npm_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRt&x=1`,
		"aligned assignment":           "API_KEY =   " + randomKey,
		"qualified field name":         "svc/portal2_internal_api_token = portal2_internal_api_token",
		"literal backslash":            `C:\nportal2_internal_api_token = portal2_internal_api_token`,
		"escaped backslash":            `{"cmd":"cd C:\\nportal2_internal_api_token = portal2_internal_api_token"}`,
		"api_token in a value":         "Authorization: Bearer " + apiTokenValue,
		"widget host in a path":        "https://evil.test/ccm19.de?apiKey=" + randomKey,
		"widget host, no query":        "https://cloud.ccm19.de/api_key=" + randomKey,
		"image in a path, not a query": "https://cdn.example.test/logo.png/api_key=" + randomKey,
		"zapier, not a template":       "https://hooks.zapier.com/hooks/catch/1/x?secret=" + randomKey,
		"incidental counting run":      "Authorization: Bearer Zq8Lr2Vx6T123456Mb7Kc1Hd9F",
		"signed jwt, short claims":     `{"access_token": "eyJhbGciOiJIUzI1NiJ9.eyJhIjoxfQ.Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRtYuIoAb"}`,
		"env-shaped bearer":            "Authorization: Bearer process.env.Zq8Lr2-Vx6Tn4Mb7K",
		"anthropic oauth token":        "Authorization: Bearer sk-ant-oat01-" + randomKey,
		"key beside a widget key":      "https://x.ccm19.de/widget?apiKey=" + figmaLikeKey + "&client_secret=" + randomKey,
		"private image key":            "https://api.example.test/avatar.png?access_token=" + randomKey,
		"plus inside a field name":     `{"cfg+portal2_internal_api_token": "portal2_internal_api_token"}`,
		"hash inside a field name":     `{"cfg#portal2_internal_api_token": "portal2_internal_api_token"}`,
		"key after a plus":             "api_key=+" + randomKey,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.True(t, ruleSet(t, content)[gitleaks.GenericAPIKeyRuleID], "missed %q", content)
		})
	}
}

// JSON payloads are scanned as YAML, so an escaped quote no longer hides the
// label, and the reported span still points into the original JSON.
func TestGenericAPIKey_ScansJSONAsYAML(t *testing.T) {
	t.Parallel()
	content := `{"snippet":"headers = { \"Gram-Key\" = \"` + randomKey + `\" }"}`
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	require.NotEmpty(t, result.Findings)
	for _, f := range result.Findings {
		require.Equal(t, f.Match, content[f.StartPos:f.EndPos])
	}
	require.Equal(t, randomKey, result.Findings[0].Match)
}

// A secret that spans a JSON escape cannot be mapped back from the YAML view,
// so the scanner falls back to the plain string and every span stays valid.
func TestGenericAPIKey_FallsBackToPlainText(t *testing.T) {
	t.Parallel()
	content := `{"a":"api_key: ` + randomKey + `","b":"access_token: Zq8Lr2Vx6Tn4\/Mb7Kc1Hd9Fs3Gw5Jy0P"}`
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	require.NotEmpty(t, result.Findings)
	for _, f := range result.Findings {
		require.Equal(t, f.Match, content[f.StartPos:f.EndPos])
	}
}

// YAML can only add findings. Compact JSON keeps an AWS key pair on one line,
// which the pair rule needs; as YAML the fields are more than four lines apart.
func TestScan_KeepsPlainFindingsThatYAMLLoses(t *testing.T) {
	t.Parallel()
	content := `{"AccessKeyId":"` + fakeAccessKeyID + `","a":1,"b":2,"c":3,"d":4,"e":5,"SecretAccessKey":"` + fakeSecret + `"}`
	require.True(t, ruleSet(t, content)[gitleaks.SecretAccessKeyRuleID])
}

// A YAML finding that cannot be mapped back is dropped on its own; the other
// YAML findings are kept with spans in the original JSON.
func TestScan_KeepsMappableYAMLFindings(t *testing.T) {
	t.Parallel()
	content := `{"a":"headers = { \"Gram-Key\" = \"` + randomKey + `\" }","b":"access_token: Zq8Lr2Vx6Tn4\/Mb7Kc1Hd9Fs3Gw5Jy0P"}`
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	var found bool
	for _, f := range result.Findings {
		require.Equal(t, f.Match, content[f.StartPos:f.EndPos])
		found = found || f.Match == randomKey
	}
	require.True(t, found, "the Gram-Key value is reported")
}

// A Stripe key in the real format is still reported, by the Stripe rule.
func TestGenericAPIKey_LeavesStripeKeysToStripeRule(t *testing.T) {
	t.Parallel()
	got := ruleSet(t, "Authorization: Bearer sk_live_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0P")
	require.True(t, got["secret.stripe_access_token"])
	require.False(t, got[gitleaks.GenericAPIKeyRuleID])
}

// Adjacent assignments that share a delimiter are each reported at their own
// source range.
func TestGenericAPIKey_ReportsAdjacentAssignments(t *testing.T) {
	t.Parallel()
	const second = "Hx4Pw9Rk2Tz7Nq5Lv8Bc3Dj6Gm"
	cases := map[string]string{
		"lines":        "api_key: " + randomKey + "\nsecret: " + second,
		"query string": "api_key=" + randomKey + "&client_secret=" + second,
		"json":         `{"api_key":"` + randomKey + `","password":"` + second + `"}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result, err := gitleaks.NewScanner().Scan(t.Context(), content)
			require.NoError(t, err)
			for _, value := range []string{randomKey, second} {
				start := strings.Index(content, value)
				require.True(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool {
					return f.RuleID == gitleaks.GenericAPIKeyRuleID && f.StartPos == start && f.EndPos == start+len(value)
				}), "missed %q in %q", value, content)
			}
		})
	}
}

// The redaction scanner keeps the built-in generic rule and adds the precise
// one, so an Authorization header value is still masked.
func TestRedactionScanner_MasksAuthorizationHeaders(t *testing.T) {
	t.Parallel()
	for _, value := range []string{randomKey, apiTokenValue} {
		content := "Authorization: Bearer " + value
		result, err := gitleaks.NewRedactionScanner().Scan(t.Context(), content)
		require.NoError(t, err)
		start := strings.Index(content, value)
		require.True(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool {
			return f.StartPos <= start && f.EndPos >= start+len(value)
		}), "the header value %q is masked", value)
	}
}

// apiTokenValue is a credential whose text contains api_token, which is not a
// placeholder word.
const apiTokenValue = "api_token_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5"

// The AWS pair rule reads line distance, which the YAML view changes, so it
// runs only on the original text. Here the fields are too far apart in the
// source but adjacent once rendered as YAML, and the generic finding for the
// secret field is still reported at its source range.
func TestScan_ChecksAWSPairDistanceInSource(t *testing.T) {
	t.Parallel()
	content := "{\"AccessKeyId\": \"" + fakeAccessKeyID + "\",\n\n\n\n\n\n\n\"SecretAccessKey\": \"" + fakeSecret + "\"}"
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	start := strings.Index(content, fakeSecret)
	require.False(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool { return f.RuleID == gitleaks.SecretAccessKeyRuleID }))
	require.True(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool {
		return f.RuleID == gitleaks.GenericAPIKeyRuleID && f.StartPos == start && f.EndPos == start+len(fakeSecret)
	}), "the secret field keeps its generic finding")
}

// A generic value the YAML view decodes is kept when YAML brings an AWS access
// key id within the pair rule's line window.
func TestScan_KeepsDecodedGenericNearAWSIDInYAML(t *testing.T) {
	t.Parallel()
	content := "{\"AccessKeyId\": \"" + fakeAccessKeyID + "\",\n\n\n\n\n\n\n\"note\": \"headers = { \\\"Gram-Key\\\" = \\\"" + fakeSecret + "\\\" }\"}"
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	start := strings.Index(content, fakeSecret)
	require.True(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool {
		return f.RuleID == gitleaks.GenericAPIKeyRuleID && f.StartPos == start && f.EndPos == start+len(fakeSecret)
	}), "missed the decoded Gram-Key value in %s", content)
}

// A value the YAML view finds under a decoded label is reported at its intact
// copy even when another copy of the same value spans a JSON escape.
func TestScan_MapsIntactCopyBesideEscapedCopy(t *testing.T) {
	t.Parallel()
	escaped := `\u00` + fmt.Sprintf("%x", fakeSecret[0]) + fakeSecret[1:]
	content := `{"note":"headers = { \"Gram-Key\" = \"` + fakeSecret + `\" }","copy":"` + escaped + `"}`
	result, err := gitleaks.NewScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	start := strings.Index(content, fakeSecret)
	require.True(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool {
		return f.RuleID == gitleaks.GenericAPIKeyRuleID && f.StartPos == start && f.EndPos == start+len(fakeSecret)
	}), "missed the decoded Gram-Key value in %s", content)
}

// A public client key is skipped under a field name but reported and masked
// after an Authorization header, where it is used as a credential.
func TestGenericAPIKey_PublicClientKeyOnlyUnderAFieldName(t *testing.T) {
	t.Parallel()
	key := "pk_live_Zq8Lr2Vx6Tn4Mb7Kc1Hd9Fs3Gw5Jy0PaQeRt"
	for _, content := range []string{"apiKey=" + key, `{"publishableKey": "` + key + `"}`} {
		result, err := gitleaks.NewScanner().Scan(t.Context(), content)
		require.NoError(t, err)
		require.Empty(t, result.Findings, "policy reports the public key in %s", content)
	}
	for _, content := range []string{
		"Authorization: Bearer " + key,
		`{"headers": {"Authorization": "Bearer ` + key + `"}}`,
		`{"raw": "{\"Authorization\": \"Bearer ` + key + `\"}"}`,
		"Authorization: Bearer" + strings.Repeat(" ", 80) + key,
	} {
		start := strings.Index(content, key)
		covers := func(f scanners.Finding) bool { return f.StartPos <= start && f.EndPos >= start+len(key) }
		policy, err := gitleaks.NewScanner().Scan(t.Context(), content)
		require.NoError(t, err)
		require.True(t, slices.ContainsFunc(policy.Findings, func(f scanners.Finding) bool {
			return f.RuleID == gitleaks.GenericAPIKeyRuleID && f.StartPos == start && f.EndPos == start+len(key)
		}), "policy misses the key in %s", content)
		redaction, err := gitleaks.NewRedactionScanner().Scan(t.Context(), content)
		require.NoError(t, err)
		require.True(t, slices.ContainsFunc(redaction.Findings, covers), "redaction does not mask the key in %s", content)
	}
}

// The redaction scanner masks provider look-alikes too: the provider-format
// check applies only to policy findings.
func TestRedactionScanner_MasksProviderLookalikes(t *testing.T) {
	t.Parallel()
	const value = "sk_test_DEMO_KEY_Zq8Lr2Vx6Tn4Mb7Kc1Hd9F"
	content := "Authorization: Bearer " + value
	require.False(t, ruleSet(t, content)[gitleaks.GenericAPIKeyRuleID])
	result, err := gitleaks.NewRedactionScanner().Scan(t.Context(), content)
	require.NoError(t, err)
	start := strings.Index(content, value)
	require.True(t, slices.ContainsFunc(result.Findings, func(f scanners.Finding) bool {
		return f.StartPos <= start && f.EndPos >= start+len(value)
	}))
}
