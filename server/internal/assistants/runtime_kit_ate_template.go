package assistants

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/google/uuid"
	ateapiv1 "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/speakeasy-api/gram/server/internal/assistants/ateproof"
	"github.com/speakeasy-api/gram/server/internal/requestorigin"
)

const (
	ateProjectSelector = "?project_id="
	atePlaceholder     = "ate-egress-placeholder"
	ateTrustMount      = "/run/ate/egress-trust-bundle"

	// ateKitCPUMillicores is the vCPU limit booked per ATE Kit actor (1 vCPU).
	ateKitCPUMillicores int64 = 1000

	// ateKitMemoryBytes is the memory limit booked per ATE Kit actor (1 GiB).
	ateKitMemoryBytes int64 = 1 << 30 // 1 GiB

	// ateKitWakeupTimeoutSeconds bounds how long ATE waits for kit-ate-init /readyz on wakeup.
	ateKitWakeupTimeoutSeconds int32 = 120

	// ateHTTPSPort is the sole outbound destination port permitted by actor egress policy.
	ateHTTPSPort int32 = 443

	// ateTemplateDigestSuffixLen is the number of lowercase hex characters from
	// the image sha256 digest appended to the ActorTemplate base name.
	ateTemplateDigestSuffixLen = 12

	// maxATETemplateBaseLen bounds the base template name so "<base>-<12-hex>" fits in a 63-char DNS label.
	maxATETemplateBaseLen = maxATEDNSLabelLen - 1 - ateTemplateDigestSuffixLen
)

var (
	ateImageDigestPattern      = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	ateDigestSuffixPattern     = regexp.MustCompile(`^[0-9a-f]{12}$`)
	ateWorkerLabelKeyPattern   = regexp.MustCompile(`^(?:(?:[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?)\.)*[a-z0-9](?:[-a-z0-9]{0,61}[a-z0-9])?/[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$|^[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)
	ateWorkerLabelValuePattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)
)

func validKitATEWorkerLabel(key, val string) bool {
	if prefix, _, hasPrefix := strings.Cut(key, "/"); hasPrefix && len(prefix) > 253 {
		return false
	}
	return len(val) <= maxATEDNSLabelLen && ateWorkerLabelKeyPattern.MatchString(key) && (val == "" || ateWorkerLabelValuePattern.MatchString(val))
}

// ParseKitATEWorkerSelector parses a comma-separated list of key=value worker
// selector labels (for example "workload-type=ate-assistants,tier=prod").
func ParseKitATEWorkerSelector(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("ATE worker selector is required")
	}
	labels := map[string]string{}
	for pair := range strings.SplitSeq(raw, ",") {
		pair = strings.TrimSpace(pair)
		key, val, ok := strings.Cut(pair, "=")
		if !ok || key == "" || strings.Contains(val, "=") {
			return nil, errors.New("ATE worker selector must be comma-separated key=value pairs")
		}
		if !validKitATEWorkerLabel(key, val) {
			return nil, fmt.Errorf("invalid ATE worker selector label %q=%q", key, val)
		}
		if _, dup := labels[key]; dup {
			return nil, fmt.Errorf("duplicate ATE worker selector label %q", key)
		}
		labels[key] = val
	}
	if err := validateKitATEWorkerSelector(labels); err != nil {
		return nil, err
	}
	return labels, nil
}

func validateKitATEWorkerSelector(labels map[string]string) error {
	if len(labels) == 0 || len(labels) > 10 {
		return errors.New("ATE worker selector must contain between one and ten labels")
	}
	for key, val := range labels {
		if !validKitATEWorkerLabel(key, val) {
			return fmt.Errorf("invalid ATE worker selector label %q=%q", key, val)
		}
	}
	return nil
}

// kitATEImageDigest extracts the canonical "sha256:<64-lowercase-hex>" digest
// from an explicit digest-pinned OCI image reference, ignoring any mutable tag
// component (for example "<repo>:sha-<commit>@sha256:<digest>").
func kitATEImageDigest(ref string) (string, error) {
	if !kitGKEExplicitImage(ref) {
		return "", errors.New("ATE image must be an explicit digest-pinned reference")
	}
	_, digest, ok := strings.Cut(ref, "@")
	if !ok || !ateImageDigestPattern.MatchString(digest) {
		return "", errors.New("ATE image must include a canonical @sha256:<64-hex> digest")
	}
	return digest, nil
}

func kitATETemplateVersionName(baseTemplate, imageDigest string) string {
	hexDigest := strings.TrimPrefix(imageDigest, "sha256:")
	return baseTemplate + "-" + hexDigest[:ateTemplateDigestSuffixLen]
}

func kitATETemplateVersionMatches(baseTemplate, actual string) bool {
	if actual == baseTemplate {
		return true
	}
	suffix, ok := strings.CutPrefix(actual, baseTemplate+"-")
	return ok && ateDigestSuffixPattern.MatchString(suffix)
}

func (k *KitATERuntimeBackend) ensureTemplate(ctx context.Context) error {
	_, err := k.config.Client.GetAtespace(ctx, &ateapiv1.GetAtespaceRequest{
		Atespace: &ateapiv1.ObjectRef{Atespace: "", Name: k.config.Atespace},
	})
	if status.Code(err) == codes.NotFound {
		return fmt.Errorf("ATE atespace %q does not exist; pre-create it before enabling the ATE backend", k.config.Atespace)
	}
	if err != nil {
		return fmt.Errorf("verify ATE atespace: %w", err)
	}

	templateName := k.templateVersionName()
	desired := k.desiredTemplate(templateName)

	existing, err := k.config.Client.GetActorTemplate(ctx, &ateapiv1.GetActorTemplateRequest{
		ActorTemplate: k.actorRef(templateName),
	})
	if status.Code(err) == codes.NotFound {
		existing, err = k.config.Client.CreateActorTemplate(ctx, &ateapiv1.CreateActorTemplateRequest{
			ActorTemplate: desired,
		})
		if status.Code(err) == codes.AlreadyExists {
			existing, err = k.config.Client.GetActorTemplate(ctx, &ateapiv1.GetActorTemplateRequest{
				ActorTemplate: k.actorRef(templateName),
			})
		}
	}
	if err != nil {
		return fmt.Errorf("ensure ATE actor template: %w", err)
	}

	if !matchesKitATETemplate(existing, desired, k.imageDigest) {
		return errors.New("ATE template does not match the configured Kit image digest, worker selector, and rootfs contract")
	}
	return nil
}

func ateInferenceEndpoint(server *url.URL) string {
	return requestorigin.URLOrigin(server.String()) + "/chat/completions"
}

func (k *KitATERuntimeBackend) desiredTemplate(templateName string) *ateapiv1.ActorTemplate {
	return &ateapiv1.ActorTemplate{
		Metadata: &ateapiv1.ResourceMetadata{
			Atespace:   k.config.Atespace,
			Name:       templateName,
			Uid:        "",
			Version:    0,
			CreateTime: nil,
			UpdateTime: nil,
			DeleteTime: nil,
		},
		WorkerSelector: &ateapiv1.Selector{MatchLabels: maps.Clone(k.config.WorkerSelector)},
		Containers: []*ateapiv1.Container{{
			Name:    "kit",
			Image:   k.config.Image,
			Command: []string{"/usr/local/bin/kit-ate-init"},
			Args:    nil,
			Env: []*ateapiv1.EnvVar{
				{Name: ateproof.PublicKeyEnv, Value: base64.StdEncoding.EncodeToString(k.config.SigningKey[ed25519.SeedSize:])},
				{Name: "SSL_CERT_FILE", Value: ateTrustMount + "/trust-bundle.pem"},
				{Name: "OPENROUTER_BASE_URL", Value: ateInferenceEndpoint(k.config.ServerURL)},
				{Name: "OPENROUTER_API_KEY", Value: atePlaceholder},
			},
			WakeupProbe: &ateapiv1.WakeupProbe{
				HttpGet:        &ateapiv1.HttpGetAction{Port: ateInitPort, Path: "/readyz"},
				TimeoutSeconds: ateKitWakeupTimeoutSeconds,
			},
			VolumeMounts:    []*ateapiv1.VolumeMount{{Name: "egress-trust", MountPath: ateTrustMount}},
			SecurityContext: nil,
			Resources:       nil,
		}},
		Volumes: []*ateapiv1.Volume{{
			Name: "egress-trust", DurableDir: nil, External: nil, Image: nil,
			SystemInfo: &ateapiv1.SystemInfoVolumeSource{
				DataSources: []*ateapiv1.SystemInfoDataSource{{
					ActorMetadata: nil,
					TrustBundle: &ateapiv1.TrustBundleDataSource{
						Names: []string{"egress-mitm.ate.dev", "system-roots.ate.dev"},
						Path:  "trust-bundle.pem",
					},
				}},
			},
		}},
		SnapshotConfig: &ateapiv1.SnapshotConfig{
			StorageLocation:      "",
			PreferredFidelity:    ateapiv1.SnapshotFidelity_SNAPSHOT_FIDELITY_ROOTFS,
			GoldenSnapshotConfig: &ateapiv1.GoldenSnapshotConfig{Mode: ateapiv1.GoldenSnapshotMode_GOLDEN_SNAPSHOT_MODE_DISABLED},
		},
		Resources: &ateapiv1.ResourceRequirements{
			Limits: &ateapiv1.Resources{
				CpuMillicores: ateKitCPUMillicores,
				MemoryBytes:   ateKitMemoryBytes,
			},
		},
		GoldenEgressPolicy: nil,
		Status:             nil,
	}
}

func matchesKitATETemplate(existing, desired *ateapiv1.ActorTemplate, expectedDigest string) bool {
	if existing == nil || desired == nil {
		return false
	}
	containers := existing.GetContainers()
	if len(containers) != 1 || len(desired.GetContainers()) != 1 {
		return false
	}
	existingDigest, err := kitATEImageDigest(containers[0].GetImage())
	if err != nil || existingDigest != expectedDigest {
		return false
	}
	normExisting, ok := proto.Clone(existing).(*ateapiv1.ActorTemplate)
	if !ok {
		return false
	}
	normDesired, ok := proto.Clone(desired).(*ateapiv1.ActorTemplate)
	if !ok {
		return false
	}
	normExisting.Metadata = nil
	normExisting.Status = nil
	normExisting.Containers[0].Image = normDesired.Containers[0].Image
	normDesired.Metadata = nil
	normDesired.Status = nil
	return proto.Equal(normExisting, normDesired)
}

func (k *KitATERuntimeBackend) approvedGateway(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") || len(u.String())+len(ateProjectSelector)+36 > 512 {
		return false
	}
	host := strings.ToLower(u.Hostname())
	// Substrate matches authorities, not paths. Two audiences cannot share one host.
	return !strings.EqualFold(host, k.config.ServerURL.Hostname()) && kitATETrustedDNSHost(host) && slices.Contains(k.config.EgressHosts, host)
}

func ateJWTHeaderRule(host, audience string) *ateapiv1.EgressRule {
	return &ateapiv1.EgressRule{
		Http: nil, TlsPassthrough: nil,
		Https: &ateapiv1.HttpsRule{
			Hostnames: []string{host},
			Ports:     &ateapiv1.Ports{All: nil, Numbers: []int32{ateHTTPSPort}},
			Effects: &ateapiv1.HttpRuleEffects{
				ReplaceHeaders: []*ateapiv1.CredentialHeader{{
					Header: "Authorization", Prefix: "Bearer ", CredentialUri: "",
					ActorJwt: &ateapiv1.ActorJwtSource{Audiences: []string{audience}, ExpirationSeconds: 300},
				}},
			},
		},
	}
}

func (k *KitATERuntimeBackend) egressRules(gateway string, projectID uuid.UUID) ([]*ateapiv1.EgressRule, error) {
	u, err := url.Parse(gateway)
	if err != nil || !k.approvedGateway(u) || projectID == uuid.Nil || k.config.ServerURL.Scheme != "https" {
		return nil, ErrKitRuntimeBinding
	}
	selector := ateProjectSelector + projectID.String()
	rules := []*ateapiv1.EgressRule{
		ateJWTHeaderRule(strings.ToLower(k.config.ServerURL.Hostname()), ateInferenceEndpoint(k.config.ServerURL)+selector),
		ateJWTHeaderRule(strings.ToLower(u.Hostname()), gateway+selector),
	}
	// Exact HTTPS matches outrank '*'. Substrate has no CIDR exclusion here:
	// the operator must enforce private-range isolation at the egress boundary.
	if k.config.PublicHTTPS {
		rules = append(rules, &ateapiv1.EgressRule{
			Http: nil, Https: nil,
			TlsPassthrough: &ateapiv1.TlsPassthroughRule{
				Hostnames: []string{"*"},
				Ports:     &ateapiv1.Ports{All: nil, Numbers: []int32{ateHTTPSPort}},
			},
		})
	}
	return rules, nil
}

func (k *KitATERuntimeBackend) ensureEgress(ctx context.Context, entry kitATEThread, projectID uuid.UUID) error {
	desiredRules, err := k.egressRules(entry.GatewayURL, projectID)
	if err != nil {
		return err
	}
	actor := entry.ActorName
	policy, err := k.config.Client.GetActorEgressPolicy(ctx, &ateapiv1.GetActorEgressPolicyRequest{
		Actor: k.actorRef(actor),
		Name:  "default",
	})
	if !entry.Configured && status.Code(err) == codes.NotFound {
		policy, err = k.config.Client.CreateActorEgressPolicy(ctx, &ateapiv1.CreateActorEgressPolicyRequest{
			Actor: k.actorRef(actor),
			EgressPolicy: &ateapiv1.EgressPolicy{
				Metadata: &ateapiv1.ResourceMetadata{
					Atespace:   k.config.Atespace,
					Name:       "default",
					Uid:        "",
					Version:    0,
					CreateTime: nil,
					UpdateTime: nil,
					DeleteTime: nil,
				},
				Rules: desiredRules,
			},
		})
	}
	if err != nil {
		return fmt.Errorf("ensure ATE actor egress policy: %w", err)
	}

	if !slices.EqualFunc(policy.GetRules(), desiredRules, func(a, b *ateapiv1.EgressRule) bool { return proto.Equal(a, b) }) {
		return errors.New("ATE actor egress differs from its approved credential and network rules")
	}
	return nil
}
