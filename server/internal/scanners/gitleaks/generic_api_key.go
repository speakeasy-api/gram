package gitleaks

import (
	"regexp"

	"github.com/zricethezav/gitleaks/v8/config"
)

// GenericAPIKeyRuleID is the canonical id of the generic API key rule. The
// rule replaces gitleaks' built-in generic-api-key under the same id, so
// policies, exclusions and stored findings keep their key.
const GenericAPIKeyRuleID = "secret.generic_api_key"

// genericAPIKeyRuleID is the gitleaks (pre-canonical) id the rule replaces.
const genericAPIKeyRuleID = "generic-api-key"

// genericAPIKeyLabel lists the field names that say a value is a credential.
// The name must end on the credential noun and go straight to the separator,
// so identifiers that merely contain a keyword (fileKey, issueKey,
// nextPageToken, idempotencyKey, secretId, apiKeyId) never match. Bare "key"
// and "token" are left out on purpose: they name pagination cursors, file
// keys and idempotency keys far more often than credentials. Product header
// names (Gram-Key, Speakeasy-AI-Key) must start a word, so diagramKey does not
// match. A colon before a bare secret label is kept in the match so the
// ARN allowlist below can see it.
const genericAPIKeyLabel = `(?:api[_.-]?(?:key|token|secret)|access[_.-]?token|auth[_.-]?token|refresh[_.-]?token|client[_.-]?secret|secret[_.-]?(?:access[_.-]?)?key|(?:\b|_)gram[_.-]?key|(?:\b|_)speakeasy[_.-]?ai[_.-]?key|:?secret|passw(?:or)?d)` //nolint:gosec // G101: credential field names in a detection pattern, not a credential

// genericAPIKeyValue is the captured secret: 16 to 200 token characters.
const genericAPIKeyValue = `([\w+/~.=-]{16,200})` //nolint:gosec // G101: a detection pattern, not a credential

// genericAPIKeyEnd ends the value at a quote, whitespace, a separator used in
// JSON, query strings or code, an escaped newline, tab or quote, or the end of
// input.
const genericAPIKeyEnd = `(?:[\x60'"\s;,&}\]]|\\[nrt"]|$)` //nolint:gosec // G101: a detection pattern, not a credential

// The label, operator and value must be on one line: gitleaks reports a
// multi-line match with a span that cannot be narrowed to the value, and
// structured data is read through its YAML view instead.
//
// genericAPIKeyOpen allows spaces or tabs on the same line and then one
// opening quote before the value. A quote followed by a space closes a string
// instead, as in grep '^API_SECRET=' file.env, and a line break ends an empty
// assignment, so in both cases the next word is not the value.
const genericAPIKeyOpen = `[ \t]{0,3}['"\x60]?` //nolint:gosec // G101: a detection pattern, not a credential

var genericAPIKeyRegex = regexp.MustCompile(
	`(?i)` + genericAPIKeyLabel + `[ \t'"]{0,3}(?:=|:=|:|=>)` + genericAPIKeyOpen + genericAPIKeyValue + genericAPIKeyEnd +
		`|(?i)authorization[ \t'"]{0,3}:[ \t'"]{0,3}(?:bearer|token)[ \t]+` + genericAPIKeyValue + genericAPIKeyEnd,
)

// genericAPIKeyIDShapes are value shapes that are identifiers, not secrets,
// even under a credential label. Dropping them costs the rare UUID-shaped API
// key, which is the price of never flagging an id.
var genericAPIKeyIDShapes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`),   // UUID
	regexp.MustCompile(`(?i)^[0-9a-f]{8}-(?:[0-9a-f]{4}-){0,3}[0-9a-f]{0,4}$`),                 // UUID cut short in or after its 2nd to 4th group, as in truncated log lines
	regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{1,11}$`), // UUID cut short in its last group
	regexp.MustCompile(`^(?:A3T[A-Z0-9]|AKIA|ASIA|ABIA|ACCA)[A-Z2-7]{16}$`),                    // AWS access key id, which AWS logs in CloudTrail
	regexp.MustCompile(`(?i)^[0-9a-f]{24}$`),                                                   // ObjectId, Atlassian account id
	regexp.MustCompile(`(?i)^[0-7][0-9A-HJKMNP-TV-Z]{25}$`),                                    // ULID
	regexp.MustCompile(`^[0-9]+$`),                                                             // numeric id
	regexp.MustCompile(`^[^0-9]+$`),                                                            // no digit: words, slugs, enum values
}

// genericAPIKeyReference matches values with a plain lowercase path segment:
// a secret-manager or vault path, or an ARN tail, which names a secret
// rather than holding one.
var genericAPIKeyReference = regexp.MustCompile(`(?:^|/)[a-z]{3,}(?:/|$)`)

// genericAPIKeyResourceName matches lowercase kebab-case names with at least
// two words, such as a Kubernetes secret name (app-ingress-3f2a9c4e8b1d-ca).
// A field like credentials_secret often holds the name of a secret, not the
// secret.
var genericAPIKeyResourceName = regexp.MustCompile(`^(?:[a-z0-9]+-)*[a-z]{3,}-(?:[a-z0-9]+-)*[a-z]{2,}(?:-[a-z0-9]+)*$`)

// genericAPIKeyPlaceholder matches values that spell out a credential or
// placeholder word, such as SYSTEM-API-KEY-s3cr3t, your-password-here or
// tok_abc123..., or that count up through both letters and digits, such as
// pub_abcdef123456abcdef or 0123456789abcdef. A random key almost never
// contains these words, or both an abcdef and a 123456 run; docs, repros and
// test fixtures almost always do.
var genericAPIKeyPlaceholder = regexp.MustCompile(`(?i)secret|s3cr3t|passw|api[_.-]?key|example|placeholder|change[_.-]?me|dummy|fake|redacted|xxxx|abc123|abcdef[\w+/~.=-]*123456|123456[\w+/~.=-]*abcdef|\*\*\*|\.\.\.`)

// genericAPIKeyUnsignedJWT matches JWT-shaped values that cannot be a working
// token: one or two parts, or a signature under 16 characters, as in docs
// payload examples and tampered-token tests. A signed JWT has a signature of
// at least 43 characters (HMAC-SHA256), whatever the length of its claims.
var genericAPIKeyUnsignedJWT = regexp.MustCompile(`^eyJ[\w-]+(?:\.[\w-]*|\.[\w-]+\.[\w-]{0,15})?$`)

// genericAPIKeyEnvReference matches values that are a whole environment
// variable reference, such as process.env.STRIPE_KEY_2, which reads a secret
// rather than holds one.
var genericAPIKeyEnvReference = regexp.MustCompile(`^(?:process\.env|import\.meta\.env|os\.environ)\.[A-Za-z_][A-Za-z0-9_]*$`)

// genericAPIKeyTrackingPixelQuery matches the end of a URL path at a GIF
// file, followed by the start of its query string: an email open-tracking
// pixel (open.gif?app_key=...), whose key every mail client that loads the
// image sends. Private images are served as PNG, JPEG or WebP, so their keys
// stay reported.
var genericAPIKeyTrackingPixelQuery = regexp.MustCompile(`(?i)\.gif\?[^?#]*$`)

// genericAPIKeyPublicURLParams match a URL, up to the value, whose query
// parameter is not a credential: a public embed key that every visitor's
// browser sends (the CCM19 cookie-consent widget's apiKey, Datadog browser
// intake's dd-api-key client token), or the secret of a Zapier template share
// link, which only lets the holder view and copy the template's steps. Only
// that parameter is skipped; any other key in the same URL is still reported.
// The JSON escapes \/ and \u0026 are allowed for stored JSON text.
var genericAPIKeyPublicURLParams = []*regexp.Regexp{
	publicURLParam(`ccm19\.de`, `apikey`),
	publicURLParam(`browser-intake(?:-[a-z0-9]+)*-datadoghq\.(?:com|eu)`, `dd-api-key`),
	publicURLParam(`zapier\.com\\?/templates`, `secret`),
}

// publicURLParam matches an http(s) URL on host (or a subdomain of it) that
// ends with param= in its query string.
func publicURLParam(host, param string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)^https?:(?:\\?/){2}(?:[a-z0-9-]+\.)*` + host +
		`(?:(?:[:/]|\\/)[^?#]*)?\?(?:[^#]*(?:&|\\u0026))?` + param + `=$`)
}

// genericAPIKeyPublicKeys matches keys that providers publish for use in
// browsers and apps, so they are not secrets: a PostHog project token (phc_
// and 43 letters or digits) can only send events and evaluate flags, a Stripe
// publishable key (pk_live_, pk_test_) only creates tokens in the browser, and
// an Intercom mobile SDK key (ios_sdk-, android_sdk-) ships inside the app.
// The secret keys of these providers (phx_, phs_, sk_, rk_, Intercom access
// tokens) are not matched and are still reported. Only policy checks skip these
// keys, and only under a field name: after an Authorization header they are
// used as credentials, and redaction masks them everywhere.
var genericAPIKeyPublicKeys = regexp.MustCompile(`^(?:phc_[A-Za-z0-9]{43}|pk_(?:live|test)_[A-Za-z0-9]{24,}|(?:ios|android)_sdk-[0-9a-f]{40})$`)

// genericAPIKeyAuthorizationMatch matches a full match of the rule's
// Authorization header branch, which starts at the header name.
var genericAPIKeyAuthorizationMatch = regexp.MustCompile(`(?i)^authorization`)

// genericAPIKeyARNResource matches a match that starts at the resource type of
// a Secrets Manager ARN (arn:aws:secretsmanager:...:secret:name), which names
// a secret rather than assigning one. It is tested against the whole match.
var genericAPIKeyARNResource = regexp.MustCompile(`(?i)^:secret:`)

// genericAPIKeyRule is a high-precision replacement for gitleaks' built-in
// generic-api-key rule. The built-in rule flags any random-looking value whose
// field name merely contains access, auth, key or token, so opaque ids (file
// keys, issue keys, paging cursors, UUIDs) are reported as secrets. This rule
// trades recall for precision: it reports only values under a field name that
// names a credential, or in an Authorization header, and never a value shaped
// like an id. Provider-specific rules still cover prefixed keys.
func genericAPIKeyRule() config.Rule {
	//nolint:exhaustruct_v5 // third-party gitleaks rule; only the set fields are relevant
	return config.Rule{
		RuleID:      genericAPIKeyRuleID,
		Description: "Detected a generic API key or credential assigned to a credential field.",
		Regex:       genericAPIKeyRegex,
		Entropy:     3.5,
		Keywords:    []string{"api", "token", "secret", "passw", "authorization", "gram", "speakeasy"},
		Allowlists: []*config.Allowlist{
			//nolint:exhaustruct_v5 // third-party gitleaks allowlist; only the set fields are relevant
			{Description: "identifier shapes", Regexes: genericAPIKeyIDShapes},
			//nolint:exhaustruct_v5 // third-party gitleaks allowlist; only the set fields are relevant
			{Description: "unsigned or cut-short jwts", Regexes: []*regexp.Regexp{genericAPIKeyUnsignedJWT}},
			//nolint:exhaustruct_v5 // third-party gitleaks allowlist; only the set fields are relevant
			{Description: "secret references", Regexes: []*regexp.Regexp{genericAPIKeyReference, genericAPIKeyResourceName, genericAPIKeyEnvReference}},
			//nolint:exhaustruct_v5 // third-party gitleaks allowlist; only the set fields are relevant
			{Description: "secrets manager arns", RegexTarget: "match", Regexes: []*regexp.Regexp{genericAPIKeyARNResource}},
			//nolint:exhaustruct_v5 // third-party gitleaks allowlist; only the set fields are relevant
			{Description: "placeholder values", Regexes: []*regexp.Regexp{genericAPIKeyPlaceholder}},
		},
	}
}
