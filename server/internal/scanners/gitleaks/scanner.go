// Package gitleaks is the single home for gitleaks-based secret scanning. It
// owns the gitleaks detector lifecycle, batch/single scanning, and conversion
// of raw gitleaks findings into the shared scanners.Finding domain type. Both
// the streams subscriber (this package's Handler) and the risk_analysis
// activity consume it.
//
// The detector and the raw gitleaks finding type are deliberately kept
// unexported: callers scan strings and receive scanners.Finding values, never
// touching *detect.Detector or report.Finding.
package gitleaks

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zricethezav/gitleaks/v8/config"
	"github.com/zricethezav/gitleaks/v8/detect"
	"github.com/zricethezav/gitleaks/v8/report"
	"golang.org/x/sync/errgroup"

	"github.com/speakeasy-api/gram/server/internal/scanners"
	"github.com/speakeasy-api/gram/server/internal/scanners/jsonyaml"
	"github.com/speakeasy-api/gram/server/internal/stokens"
)

// Source labels findings produced by this scanner. The shared Finding topic
// distinguishes detection sources by this value.
const Source = "gitleaks"

// prefixSecret is prepended to canonical gitleaks rule ids.
const prefixSecret = "secret."

// newDetector creates a gitleaks detector from the effective config: the
// default config extended with our AWS credential rules (see awsRules).
//
// For speed, gitleaks does not run every rule's regex against every input: it
// first does a single Aho-Corasick pass for all rules' keywords and only
// evaluates a rule's regex when one of that rule's keywords is present. That
// keyword trie is built once, inside NewDetector, from Config.Keywords — so a
// keyworded rule whose keywords are absent from the trie is silently never
// evaluated. We therefore inject the AWS rules AND their keywords into the config
// and then construct the detector, rather than adding rules to an already-built
// detector (which would leave the trie stale and skip our rules).
func newDetector() (*detectorSet, error) {
	cfgs, err := effectiveConfigs()
	if err != nil {
		return nil, err
	}
	return &detectorSet{
		plain:     detect.NewDetector(cfgs.policy),
		yaml:      detect.NewDetector(cfgs.policyYAML),
		providers: cfgs.providers,
		policy:    true,
	}, nil
}

// detectorSet is what one scan runs: a detector for the source text, one for
// its YAML view, and, for policy findings, the provider key formats that
// generic findings are checked against. policy also drops generic findings
// that only echo their own label. Redaction keeps both, because masking them
// costs nothing.
type detectorSet struct {
	plain     *detect.Detector
	yaml      *detect.Detector
	providers []providerFormat
	policy    bool
}

// redactionStrictRuleID is the id the precise generic rule runs under in the
// redaction set, next to the built-in rule. Policies never see it.
const redactionStrictRuleID = "generic-api-key-strict"

// newRedactionDetector masks every generic match, including values that look
// like a provider key but lack its format.
func newRedactionDetector() (*detectorSet, error) {
	cfgs, err := effectiveConfigs()
	if err != nil {
		return nil, err
	}
	return &detectorSet{
		plain:     detect.NewDetector(cfgs.redaction),
		yaml:      detect.NewDetector(cfgs.redactionYAML),
		providers: nil,
		policy:    false,
	}, nil
}

// effectiveConfig returns the exact configuration used by every scanner: the
// pinned Gitleaks defaults plus Speakeasy's AWS secret and session-token
// extensions.
//
// It is built once per process and shared by every detector. Building it parses
// the default TOML and compiles every rule's regex, which is far more expensive
// than the detector itself. Detectors only read their config (rules are copied
// by value per match, and the compiled regexes and allowlist tries are safe for
// concurrent use), so sharing it is safe. sync.OnceValues also serializes the
// build, which matters because Gitleaks constructs its default configuration
// through process-global Viper state that races on concurrent use.
func effectiveConfig() (config.Config, error) {
	cfgs, err := effectiveConfigs()
	return cfgs.policy, err
}

// scannerConfigs holds the two rule sets a scanner can run. policy is the
// precise set used for findings, policies and enforcement. redaction keeps
// gitleaks' built-in generic-api-key rule, which reports more values, for
// callers that mask text before people read it: there a missed secret leaks,
// while masking an id costs little.
//
// The YAML variants leave out the AWS pair rule, whose line window means
// something only in the source text. Leaving it out of the YAML scan, rather
// than dropping its findings afterwards, also keeps gitleaks from using it to
// suppress a generic finding there.
type scannerConfigs struct {
	policy        config.Config
	policyYAML    config.Config
	redaction     config.Config
	redactionYAML config.Config
	providers     []providerFormat
}

var effectiveConfigs = sync.OnceValues(buildEffectiveConfigs)

func buildEffectiveConfigs() (scannerConfigs, error) {
	policy, redaction, err := buildEffectiveConfig()
	if err != nil {
		return scannerConfigs{}, err
	}
	return scannerConfigs{
		policy:        policy,
		policyYAML:    withoutRule(policy, awsSecretAccessKeyRawRuleID),
		redaction:     redaction,
		redactionYAML: withoutRule(redaction, awsSecretAccessKeyRawRuleID),
		providers:     providerFormats(policy.Rules),
	}, nil
}

// withoutRule returns cfg without one rule. Only Rules and OrderedRules
// change, so only they are copied.
func withoutRule(cfg config.Config, ruleID string) config.Config {
	cfg.Rules = maps.Clone(cfg.Rules)
	delete(cfg.Rules, ruleID)
	cfg.OrderedRules = slices.DeleteFunc(slices.Clone(cfg.OrderedRules), func(id string) bool { return id == ruleID })
	return cfg
}

func buildEffectiveConfig() (config.Config, config.Config, error) {
	base, err := detect.NewDetectorDefaultConfig()
	if err != nil {
		return config.Config{}, config.Config{}, fmt.Errorf("create gitleaks detector: %w", err)
	}

	cfg := base.Config
	for _, rule := range awsRules() {
		// Validate explicitly: constructing config.Rule values in Go bypasses the
		// TOML translation path that would normally call Validate, so a malformed
		// rule (e.g. a SecretGroup past the regex's capture count) would otherwise
		// fail silently as a rule that never matches. Surface it at startup.
		if err := rule.Validate(); err != nil {
			return config.Config{}, config.Config{}, fmt.Errorf("invalid AWS gitleaks rule %q: %w", rule.RuleID, err)
		}
		cfg.Rules[rule.RuleID] = rule
		cfg.OrderedRules = append(cfg.OrderedRules, rule.RuleID)
		for _, k := range rule.Keywords {
			cfg.Keywords[strings.ToLower(k)] = struct{}{}
		}
	}

	builtinGeneric, hasBuiltinGeneric := cfg.Rules[genericAPIKeyRuleID]

	// Replace the built-in generic-api-key rule under its own id, so stored
	// findings, exclusions and disabled-rule settings keep their key.
	generic := genericAPIKeyRule()
	for _, al := range generic.Allowlists {
		if err := al.Validate(); err != nil {
			return config.Config{}, config.Config{}, fmt.Errorf("invalid generic API key allowlist %q: %w", al.Description, err)
		}
	}
	if err := generic.Validate(); err != nil {
		return config.Config{}, config.Config{}, fmt.Errorf("invalid generic API key rule: %w", err)
	}
	cfg.Rules[generic.RuleID] = generic
	for _, k := range generic.Keywords {
		cfg.Keywords[strings.ToLower(k)] = struct{}{}
	}

	// An AWS access key id (AKIA/ASIA...) is an identifier, not a secret — AWS
	// logs it in CloudTrail — so we do not surface it as a leaked-secret finding.
	// But the composite aws-secret-access-key rule needs it as a proximity anchor,
	// so we keep the built-in rule evaluated and only suppress its own report via
	// SkipReport (the finding still counts for RequiredRules matching).
	if r, ok := cfg.Rules[awsAccessTokenRuleID]; ok {
		r.SkipReport = true
		cfg.Rules[awsAccessTokenRuleID] = r
	}

	// The redaction set is the same, except that it keeps the built-in
	// generic-api-key rule. Rules is the only field the two sets change, so it
	// is the only one copied.
	redaction := cfg
	redaction.Rules = maps.Clone(cfg.Rules)
	if hasBuiltinGeneric {
		redaction.Rules[genericAPIKeyRuleID] = builtinGeneric
		// Keep the precise rule too, under its own id: the built-in rule does
		// not read Authorization: Bearer values.
		strict := generic
		strict.RuleID = redactionStrictRuleID
		redaction.Rules[strict.RuleID] = strict
	}

	return cfg, redaction, nil
}

// ReportableRuleIDs returns the canonical rule IDs the effective scanner can
// emit. It deliberately exposes only stable Speakeasy identifiers, never Gitleaks
// configuration or detector types. Rules retained only as composite anchors are
// excluded because SkipReport prevents them from producing findings.
func ReportableRuleIDs() ([]string, error) {
	ruleIDs, err := reportableRuleIDs()
	if err != nil {
		return nil, err
	}
	// Callers own the returned slice; the memoized one stays immutable.
	return slices.Clone(ruleIDs), nil
}

// reportableRuleIDs computes the sorted reportable rule ids once. Never hand
// its slice to callers directly.
var reportableRuleIDs = sync.OnceValues(func() ([]string, error) {
	cfg, err := effectiveConfig()
	if err != nil {
		return nil, err
	}

	canonicalToRaw := make(map[string]string, len(cfg.OrderedRules))
	for _, rawID := range cfg.OrderedRules {
		rule, ok := cfg.Rules[rawID]
		if !ok {
			return nil, fmt.Errorf("gitleaks ordered rule %q has no configuration", rawID)
		}
		if rule.SkipReport {
			continue
		}
		canonical := CanonicalRuleID(rawID)
		if err := scanners.ValidateRuleID(canonical); err != nil {
			return nil, fmt.Errorf("canonicalize gitleaks rule %q: %w", rawID, err)
		}
		if previous, exists := canonicalToRaw[canonical]; exists && previous != rawID {
			return nil, fmt.Errorf("gitleaks rules %q and %q collide as %q", previous, rawID, canonical)
		}
		canonicalToRaw[canonical] = rawID
	}

	result := make([]string, 0, len(canonicalToRaw))
	for ruleID := range canonicalToRaw {
		result = append(result, ruleID)
	}
	slices.Sort(result)
	return result, nil
})

// Scanner is the single gitleaks scanner used across the codebase — batch
// fan-out (the risk-analysis activity), the streams subscriber, and the
// real-time enforcement path. It holds a fixed, warm set of at most NumCPU
// detectors on a buffered channel that doubles as a semaphore. Concurrent Scan
// calls check a detector out (exclusive ownership — DetectString is not safe for
// concurrent use on a single instance) and return it warm, so each detector's
// expensive rule compilation is paid once and reused for the Scanner's lifetime.
// Detectors are created lazily on first use of each slot, so a serial caller
// only ever materializes one. A long-lived caller that wants the first scan
// warm can prime the Scanner once at startup with a throwaway Scan.
type Scanner struct {
	// detectors is a fixed-capacity free list. A nil slot is one whose detector
	// has not been created yet; a non-nil slot is a warm, reusable detector.
	// Its capacity caps both the live detector count and Scan concurrency.
	detectors   chan *detectorSet
	stokenCodec *stokens.Codec
	// newDetector builds a detector with the scanner's rule set.
	newDetector func() (*detectorSet, error)
}

// NewScanner creates a new Scanner with a warm detector set sized to NumCPU.
// It runs the precise rule set used for findings, policies and enforcement.
func NewScanner() *Scanner {
	return newScanner(newDetector)
}

// NewRedactionScanner creates a Scanner for callers that mask secrets in text
// before people read it. It reports more values than NewScanner: it keeps
// gitleaks' built-in generic-api-key rule, so an unlabeled or id-shaped
// credential is masked too. Do not use it for policy findings.
func NewRedactionScanner() *Scanner {
	return newScanner(newRedactionDetector)
}

func newScanner(build func() (*detectorSet, error)) *Scanner {
	n := runtime.NumCPU()
	s := &Scanner{
		detectors:   make(chan *detectorSet, n),
		stokenCodec: stokens.NewCodec(),
		newDetector: build,
	}
	for range n {
		s.detectors <- nil
	}
	return s
}

// Prime eagerly materializes one detector and returns it to the warm set so
// the first Scan does not pay rule compilation on the hot path, and any
// detector-init failure surfaces at startup rather than on the first request.
// It is intended to be called once, during construction, before the Scanner is
// shared across goroutines. It is not idempotent: because the free list is a
// FIFO of initially-nil slots, each call materializes one more detector (up to
// NumCPU) rather than reusing the first — repeated calls just warm extra slots,
// which is harmless but not a no-op.
func (s *Scanner) Prime() error {
	select {
	case d := <-s.detectors:
		if d != nil {
			// Already warm; hand it back untouched.
			s.detectors <- d
			return nil
		}
		nd, err := s.newDetector()
		if err != nil {
			s.detectors <- nil // leave the slot uncreated for a later retry
			return err
		}
		s.detectors <- nd
		return nil
	default:
		// Every slot is checked out (not possible during single-threaded
		// construction); nothing to prime.
		return nil
	}
}

// Scan scans a single message with a detector checked out from the warm set,
// blocking until a slot is free. Safe for concurrent use: each call holds its
// detector exclusively until it returns it.
func (s *Scanner) Scan(ctx context.Context, content string) (scanners.Result, error) {
	stokenCount, countErr := s.stokenCodec.Count(ctx, content)
	select {
	case <-ctx.Done():
		return scanners.Result{Findings: nil, STokens: int64(stokenCount), Completed: false}, fmt.Errorf("abort: %w", ctx.Err())
	default:
		// carry on
	}

	// Check a detector out of the warm set. This blocks when every slot is
	// checked out (concurrency saturated), so the receive must be context-aware:
	// otherwise a canceled request/workflow would stay parked here until an
	// unrelated Scan happens to return a detector. Only the receive case removes
	// from the channel, so a ctx.Done() abort leaves the semaphore untouched.
	var d *detectorSet
	select {
	case <-ctx.Done():
		return scanners.Result{Findings: nil, STokens: int64(stokenCount), Completed: false}, fmt.Errorf("abort: %w", ctx.Err())
	case d = <-s.detectors:
	}
	if d == nil {
		var err error
		d, err = s.newDetector()
		if err != nil {
			s.detectors <- nil // leave the slot uncreated for a later retry
			return scanners.Result{Findings: nil, STokens: int64(stokenCount), Completed: false}, err
		}
	}
	defer func() { s.detectors <- d }()

	findings, err := detectFindings(ctx, d, content)
	if err != nil {
		return scanners.Result{Findings: nil, STokens: int64(stokenCount), Completed: false}, fmt.Errorf("abort: %w", err)
	}
	return scanners.Result{
		Findings:  findings,
		STokens:   int64(stokenCount),
		Completed: countErr == nil,
	}, nil
}

func (s *Scanner) ScanBatch(ctx context.Context, contents []string) ([]scanners.Result, error) {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(runtime.NumCPU())

	results := make([]scanners.Result, len(contents))
	for i, content := range contents {
		g.Go(func() error {
			result, err := s.Scan(ctx, content)
			results[i] = result
			if err != nil {
				return fmt.Errorf("scan content: %w", err)
			}
			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return results, fmt.Errorf("errgroup: %w", err)
	}

	return results, nil
}

// detectFindings scans content as plain text and, when content is JSON, also
// as YAML, so JSON escapes neither hide a credential's label (\napi_key,
// \"Gram-Key\") nor run into its value. YAML findings are moved back onto
// content and added to the plain-text findings, so YAML can only add findings:
// rules that depend on the source layout, such as the AWS pair rule's line
// window, keep what the plain scan finds. A YAML finding that cannot be moved
// back (a secret that spans a JSON escape) is dropped; the plain scan is the
// floor for those.
func detectFindings(ctx context.Context, d *detectorSet, content string) ([]scanners.Finding, error) {
	findings := convertFindings(content, d.keepPublicKeyUse(d.plain.DetectContext(ctx, textFragment(content))))
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("plain scan: %w", err)
	}
	scanned := jsonyaml.Reformat(content)
	if scanned == content {
		return finish(ctx, d.policyFilter(content, findings, false))
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("yaml reformat: %w", err)
	}
	type span struct {
		rule       string
		start, end int
	}
	seen := make(map[span]struct{}, len(findings))
	for _, f := range findings {
		seen[span{f.RuleID, f.StartPos, f.EndPos}] = struct{}{}
	}
	yamlFindings := d.yaml.DetectContext(ctx, textFragment(scanned))
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("yaml scan: %w", err)
	}
	remap := jsonyaml.NewRemapper(content, scanned)
	for _, f := range convertFindings(scanned, d.keepPublicKeyUse(yamlFindings)) {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("remap yaml findings: %w", err)
		}
		start, end, ok := remap.Span(f.Match, f.StartPos)
		if !ok {
			continue
		}
		key := span{f.RuleID, start, end}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		f.StartPos, f.EndPos = start, end
		findings = append(findings, f)
	}
	return finish(ctx, d.policyFilter(content, dropCoveredGeneric(findings), true))
}

// finish returns findings unless ctx ended while they were filtered.
func finish(ctx context.Context, findings []scanners.Finding) ([]scanners.Finding, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("filter findings: %w", err)
	}
	return findings, nil
}

// textFragment wraps text the way Detector.DetectString does; the other
// fields describe files and commits, which a chat message does not have.
func textFragment(raw string) detect.Fragment {
	return detect.Fragment{Raw: raw} //nolint:exhaustruct_v5 // file and commit fields do not apply to text
}

// policyFilter drops the generic findings that policy checks must not report:
// provider look-alikes and values that only repeat their own label. isJSON says content parsed as JSON, so a
// backslash in it can start an escape.
func (d *detectorSet) policyFilter(content string, findings []scanners.Finding, isJSON bool) []scanners.Finding {
	if !d.policy {
		return findings
	}
	return dropPublicWidgetKeys(content, dropEchoedLabels(content, dropProviderLookalikes(findings, d.providers), isJSON))
}

// maxURLLookback bounds how far back dropPublicWidgetKeys looks for the start
// of the URL a finding sits in.
const maxURLLookback = 2048

// dropPublicWidgetKeys removes generic findings for a URL query parameter
// that is public: a widget or telemetry host's documented public parameter,
// a Zapier template share link, or a key on a tracking pixel. Every client
// that loads the URL sends those keys.
func dropPublicWidgetKeys(content string, findings []scanners.Finding) []scanners.Finding {
	out := findings[:0]
	for _, f := range findings {
		if f.RuleID == GenericAPIKeyRuleID && inPublicWidgetQuery(content, f.StartPos) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// inPublicWidgetQuery reports whether pos is the value of a public URL query
// parameter. It reads back to the start of the URL: the first whitespace,
// quote or bracket before pos. A URL wrapped across lines, as in raw email,
// is read from the line it ends on.
func inPublicWidgetQuery(content string, pos int) bool {
	end := min(pos, len(content))
	i := end
	for i > 0 && end-i < maxURLLookback && strings.IndexByte(" \t\r\n'\"\x60<>()[]{}|", content[i-1]) < 0 {
		i--
	}
	url := content[i:end]
	if !strings.Contains(url, "?") {
		return false
	}
	if genericAPIKeyTrackingPixelQuery.MatchString(url) {
		return true
	}
	return slices.ContainsFunc(genericAPIKeyPublicURLParams, func(re *regexp.Regexp) bool { return re.MatchString(url) })
}

// keepPublicKeyUse drops, for policy checks, generic findings whose value is a
// key that providers publish for browsers and apps, when the match put it
// under a field name. A match of the Authorization header branch is kept: there
// the key is used as a credential. It reads the full match of the scan that
// produced it, so the decision holds for both the plain text and the YAML
// view, before their findings are merged.
func (d *detectorSet) keepPublicKeyUse(raw []report.Finding) []report.Finding {
	if !d.policy {
		return raw
	}
	out := raw[:0]
	for _, f := range raw {
		if f.RuleID == genericAPIKeyRuleID && genericAPIKeyPublicKeys.MatchString(f.Secret) &&
			!genericAPIKeyAuthorizationMatch.MatchString(f.Match) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// dropEchoedLabels removes generic-api-key findings whose value is the label
// right before it, as in PORTAL_API_TOKEN = portal_api_token. Such a value is
// a variable name, not a credential.
func dropEchoedLabels(content string, findings []scanners.Finding, isJSON bool) []scanners.Finding {
	out := findings[:0]
	for _, f := range findings {
		label := labelBefore(content, f.StartPos, isJSON)
		if f.RuleID == GenericAPIKeyRuleID && label != "" && strings.EqualFold(label, f.Match) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// labelBefore returns the field name before the assignment that ends at pos:
// it skips quotes, whitespace and assignment operators, then reads back over
// the characters a field name can have. It returns "" when the name does not
// start at a clear boundary, such as after a slash, a colon or a non-ASCII
// letter, because only part of the name would be read; the finding is then
// kept. A diff "+" or comment "#" that starts a line is a clear boundary,
// as in +PORTAL2_INTERNAL_API_TOKEN = portal2_internal_api_token.
func labelBefore(content string, pos int, isJSON bool) string {
	i := min(pos, len(content))
	for i > 0 && strings.IndexByte(" \t\r\n'\"\x60=:>\\", content[i-1]) >= 0 {
		i--
	}
	end := i
	for i > 0 && isLabelByte(content[i-1]) {
		i--
	}
	if i == end {
		return ""
	}
	// In JSON text a label can follow an escaped newline or tab, as in
	// "...\nAPI_TOKEN = api_token"; the letter after the backslash is not
	// part of the label. The backslash starts an escape only when an odd
	// number of backslashes precede the letter. Elsewhere it is a literal
	// character, and the name is not clear.
	if i > 0 && content[i-1] == '\\' {
		if !isJSON || end-i < 2 || strings.IndexByte("nrt", content[i]) < 0 || backslashesBefore(content, i)%2 == 0 {
			return ""
		}
		return content[i+1 : end]
	}
	if i > 0 && strings.IndexByte(" \t\r\n'\"\x60{[(,;&?", content[i-1]) < 0 && !lineMarkerAt(content, i-1, isJSON) {
		return ""
	}
	return content[i:end]
}

// lineMarkerAt reports whether content[pos] is a diff "+" or comment "#" that
// starts a line: at the start of content, after a line break or a quote (one
// line of a JSON array of lines), or, in JSON text, after an escaped newline.
func lineMarkerAt(content string, pos int, isJSON bool) bool {
	if content[pos] != '+' && content[pos] != '#' {
		return false
	}
	if pos == 0 || strings.IndexByte("\r\n\"'", content[pos-1]) >= 0 {
		return true
	}
	return isJSON && pos >= 2 && content[pos-1] == 'n' && content[pos-2] == '\\' && backslashesBefore(content, pos-1)%2 == 1
}

// backslashesBefore counts the backslashes right before pos.
func backslashesBefore(content string, pos int) int {
	n := 0
	for pos-n > 0 && content[pos-n-1] == '\\' {
		n++
	}
	return n
}

func isLabelByte(c byte) bool {
	return c == '_' || c == '.' || c == '-' ||
		('0' <= c && c <= '9') || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// dropCoveredGeneric removes generic-api-key findings whose span sits inside
// another rule's finding. Gitleaks does this within one scan; merging the
// plain and YAML scans needs it again across them.
func dropCoveredGeneric(findings []scanners.Finding) []scanners.Finding {
	out := findings[:0]
	for _, f := range findings {
		if f.RuleID == GenericAPIKeyRuleID && slices.ContainsFunc(findings, func(o scanners.Finding) bool {
			return o.RuleID != GenericAPIKeyRuleID && o.StartPos <= f.StartPos && f.EndPos <= o.EndPos
		}) {
			continue
		}
		out = append(out, f)
	}
	return out
}

// convertFindings converts raw gitleaks findings to domain Findings. Rule ids
// are canonicalized to the shared snake_case-with-dots form and line/column
// positions are mapped to byte offsets. Gitleaks ships human-readable
// descriptions that never echo the matched secret, so they pass through.
//
// The reported Match (and its span) is narrowed to the rule's SecretGroup value
// when the rule captures one — i.e. the secret itself, not the surrounding
// context. Label-anchored rules (gitleaks' generic-api-key, our
// aws-session-token, ...) match `Label: "value"` but set finding.Secret to the
// value alone; reporting the full match would mask/redact the non-sensitive
// label along with the secret. Narrowing keeps the invariant Match ==
// content[StartPos:EndPos].
func convertFindings(content string, raw []report.Finding) []scanners.Finding {
	out := make([]scanners.Finding, 0, len(raw))
	for _, f := range raw {
		startPos := lineColToBytePos(content, f.StartLine, f.StartColumn)
		endPos := min(lineColToBytePos(content, f.EndLine, f.EndColumn)+1, len(content))
		match := f.Match
		if narrowed, ns, ne, ok := narrowToSecret(content, startPos, endPos, f.Match, f.Secret); ok {
			match, startPos, endPos = narrowed, ns, ne
		}
		out = append(out, scanners.Finding{
			RuleID:      guardRuleID(CanonicalRuleID(f.RuleID)),
			Description: f.Description,
			Match:       match,
			StartPos:    startPos,
			EndPos:      endPos,
			Tags:        parseTags(f.Tags),
			Source:      Source,
			Confidence:  1.0, // gitleaks is rule-based, always 1.0

			DeadLetterReason:    "",
			McpLookupToolCallID: "",
			SpanGroupKey:        "",
			Field:               "",
			Path:                "",
		})
	}
	return out
}

// narrowToSecret locates a finding's SecretGroup value inside its full-match
// span [start,end) and returns the value plus its byte span. It returns
// ok=false — leaving the caller with the full match — when there is nothing to
// narrow (no distinct secret group) or the value cannot be located inside the
// span (a positioning edge case), so the fallback never drops a finding.
//
// The value is located by its LAST occurrence in the match: label-anchored rules
// capture the trailing value (`Label: "<secret>"`), so if the value string also
// appears earlier (e.g. inside the label), the last occurrence is the captured
// secret — the one that must stay covered.
func narrowToSecret(content string, start, end int, fullMatch, secret string) (string, int, int, bool) {
	if secret == "" || secret == fullMatch {
		return "", 0, 0, false
	}
	if start < 0 || end > len(content) || start > end {
		return "", 0, 0, false
	}
	rel := strings.LastIndex(content[start:end], secret)
	if rel < 0 {
		return "", 0, 0, false
	}
	ns := start + rel
	return secret, ns, ns + len(secret), true
}

// guardRuleID panics in test builds when id is not canonical, catching rule-id
// drift early. CanonicalRuleID is the sole producer of gitleaks rule ids, so
// this only fires on a genuinely malformed upstream gitleaks rule name.
func guardRuleID(id string) string {
	if testing.Testing() {
		if err := scanners.ValidateRuleID(id); err != nil {
			panic(fmt.Sprintf("gitleaks: %v", err))
		}
	}
	return id
}

// CanonicalRuleID prepends the `secret.` prefix to a gitleaks rule id and
// converts its kebab-case to snake_case so the result conforms to the
// canonical rule-id grammar shared across scanners.
func CanonicalRuleID(raw string) string {
	return prefixSecret + strings.ReplaceAll(strings.ToLower(raw), "-", "_")
}

// lineColToBytePos converts line and column numbers to a byte position in
// content. We iterate by byte (not rune) to match gitleaks' accounting.
//
// Gitleaks computes a column as (bytePos - prevNewlineByteIndex) + 1, where
// prevNewlineByteIndex is the byte index of the '\n' that precedes the line
// (initialized to 0 for line 0) — see
// github.com/zricethezav/gitleaks/v8/detect/location.go. That formula has an
// asymmetry we must mirror: on line 0 the first byte is column 1, but on every
// later line the '\n' byte itself occupies the "column 1" slot, so the first
// byte *after* a newline is column 2. Resetting to column 1 after a newline
// would therefore shift every finding past the first line by one byte (dropping
// the first byte of the secret and picking up a stray trailing byte).
func lineColToBytePos(content string, line, col int) int {
	if line < 0 || col <= 0 {
		return 0
	}

	currentLine := 0
	currentCol := 1

	for i := 0; i < len(content); i++ {
		if currentLine == line && currentCol == col {
			return i
		}

		if content[i] == '\n' {
			currentLine++
			// The byte right after the newline is column 2 in gitleaks'
			// accounting (the newline holds column 1), not column 1.
			currentCol = 2
		} else {
			currentCol++
		}
	}

	return len(content)
}

func parseTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	var out []string
	for _, t := range tags {
		for part := range strings.SplitSeq(t, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}
