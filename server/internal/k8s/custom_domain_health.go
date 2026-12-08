package k8s

import (
	"context"
	"fmt"
	"strings"
	"time"

	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type CustomDomainInfrastructureIssue string

const (
	CustomDomainInfrastructureIssueResourceMissing     CustomDomainInfrastructureIssue = "resource_missing"
	CustomDomainInfrastructureIssueCertificateMissing  CustomDomainInfrastructureIssue = "certificate_missing"
	CustomDomainInfrastructureIssueCertificateNotReady CustomDomainInfrastructureIssue = "certificate_not_ready"
	CustomDomainInfrastructureIssueCertificateExpired  CustomDomainInfrastructureIssue = "certificate_expired"
	CustomDomainInfrastructureIssueCertificateInvalid  CustomDomainInfrastructureIssue = "certificate_invalid"
)

type CustomDomainInfrastructureHealth struct {
	Issue                CustomDomainInfrastructureIssue
	CertificateExpiresAt *time.Time
}

type CustomDomainInfrastructureCheck struct {
	Domain                    string
	ResourceName              string
	RootResourceName          string
	WellKnownRootResourceName string
	CertSecretName            string
	ProvisionerKind           ProvisionerKind
}

// ManagedCustomDomainResource is the Kubernetes identity used for orphan reconciliation.
type ManagedCustomDomainResource struct {
	Kind   ProvisionerKind
	Name   string
	Domain string
}

var certificateGVR = schema.GroupVersionResource{
	Group:    "cert-manager.io",
	Version:  "v1",
	Resource: "certificates",
}

func (k *KubernetesClients) ListManagedCustomDomainResources(ctx context.Context) ([]ManagedCustomDomainResource, error) {
	if !k.enabled {
		return nil, nil
	}
	labelSelector := managedByLabelKey + "=" + managedByLabelValue

	resources := []ManagedCustomDomainResource{}
	ingresses, err := k.Clientset.NetworkingV1().Ingresses(k.namespace).List(ctx, metav1.ListOptions{LabelSelector: labelSelector})
	if err != nil {
		return nil, fmt.Errorf("list managed custom domain ingresses: %w", err)
	}
	for _, ingress := range ingresses.Items {
		domain := ingress.Annotations[customDomainAnnotationKey]
		if domain == "" {
			domain = ingress.Labels[customDomainLabelKey]
		}
		resources = append(resources, ManagedCustomDomainResource{
			Kind:   ProvisionerKindIngress,
			Name:   ingress.Name,
			Domain: domain,
		})
	}

	return resources, nil
}

func (k *KubernetesClients) CheckCustomDomainInfrastructure(ctx context.Context, check CustomDomainInfrastructureCheck) (CustomDomainInfrastructureHealth, error) {
	health := CustomDomainInfrastructureHealth{Issue: "", CertificateExpiresAt: nil}

	if !k.enabled {
		return health, nil
	}
	if check.ResourceName == "" {
		health.Issue = CustomDomainInfrastructureIssueResourceMissing
		return health, nil
	}

	if err := k.Provisioner(check.ProvisionerKind).Get(ctx, check.ResourceName); err != nil {
		if k8serrors.IsNotFound(err) {
			health.Issue = CustomDomainInfrastructureIssueResourceMissing
			return health, nil
		}
		return health, fmt.Errorf("get custom domain resource: %w", err)
	}
	if check.RootResourceName != "" {
		if err := k.Provisioner(check.ProvisionerKind).Get(ctx, check.RootResourceName); err != nil {
			if k8serrors.IsNotFound(err) {
				health.Issue = CustomDomainInfrastructureIssueResourceMissing
				return health, nil
			}
			return health, fmt.Errorf("get custom domain root resource: %w", err)
		}
	}
	if check.WellKnownRootResourceName != "" {
		if err := k.Provisioner(check.ProvisionerKind).Get(ctx, check.WellKnownRootResourceName); err != nil {
			if k8serrors.IsNotFound(err) {
				health.Issue = CustomDomainInfrastructureIssueResourceMissing
				return health, nil
			}
			return health, fmt.Errorf("get custom domain well-known root resource: %w", err)
		}
	}
	if check.CertSecretName == "" {
		health.Issue = CustomDomainInfrastructureIssueCertificateMissing
		return health, nil
	}

	resource, err := k.DynamicClient.Resource(certificateGVR).Namespace(k.namespace).Get(ctx, check.CertSecretName, metav1.GetOptions{})
	if err != nil {
		if k8serrors.IsNotFound(err) {
			health.Issue = CustomDomainInfrastructureIssueCertificateMissing
			return health, nil
		}
		return health, fmt.Errorf("get cert-manager certificate: %w", err)
	}
	status, err := readCertificateStatus(resource)
	if err != nil {
		return health, err
	}
	if status.secretName != check.CertSecretName {
		health.Issue = CustomDomainInfrastructureIssueCertificateInvalid
		return health, nil
	}
	// cert-manager clears notAfter when the Secret is missing, empty or cannot
	// be decoded, so its absence means no usable certificate is stored.
	if status.notAfter == nil {
		health.Issue = CustomDomainInfrastructureIssueCertificateMissing
		return health, nil
	}
	expiresAt := status.notAfter.UTC()
	health.CertificateExpiresAt = &expiresAt
	// Compare against the worker's clock so an expired certificate is reported
	// even when cert-manager is down and its Ready condition is stale.
	now := time.Now()
	if status.notBefore != nil && now.Before(*status.notBefore) {
		health.Issue = CustomDomainInfrastructureIssueCertificateInvalid
		return health, nil
	}
	if now.After(expiresAt) {
		health.Issue = CustomDomainInfrastructureIssueCertificateExpired
		return health, nil
	}
	if !certificateCoversHost(status.dnsNames, check.Domain) {
		health.Issue = CustomDomainInfrastructureIssueCertificateInvalid
		return health, nil
	}
	if !status.ready {
		health.Issue = CustomDomainInfrastructureIssueCertificateNotReady
		return health, nil
	}
	return health, nil
}

// certificateStatus holds the cert-manager Certificate fields the health check
// reads. cert-manager fills notBefore and notAfter from the issued certificate.
type certificateStatus struct {
	secretName string
	dnsNames   []string
	notBefore  *time.Time
	notAfter   *time.Time
	ready      bool
}

func readCertificateStatus(certificate *unstructured.Unstructured) (certificateStatus, error) {
	status := certificateStatus{secretName: "", dnsNames: nil, notBefore: nil, notAfter: nil, ready: false}
	var err error
	if status.secretName, _, err = unstructured.NestedString(certificate.Object, "spec", "secretName"); err != nil {
		return status, fmt.Errorf("read cert-manager certificate secret name: %w", err)
	}
	if status.dnsNames, _, err = unstructured.NestedStringSlice(certificate.Object, "spec", "dnsNames"); err != nil {
		return status, fmt.Errorf("read cert-manager certificate hostnames: %w", err)
	}
	if status.notBefore, err = readCertificateTime(certificate, "notBefore"); err != nil {
		return status, err
	}
	if status.notAfter, err = readCertificateTime(certificate, "notAfter"); err != nil {
		return status, err
	}
	conditions, _, err := unstructured.NestedSlice(certificate.Object, "status", "conditions")
	if err != nil {
		return status, fmt.Errorf("read cert-manager certificate conditions: %w", err)
	}
	generation := certificate.GetGeneration()
	for _, condition := range conditions {
		conditionMap, ok := condition.(map[string]any)
		if !ok || conditionMap["type"] != "Ready" || conditionMap["status"] != "True" {
			continue
		}
		// Ready observed for an older generation, or with no generation once the
		// spec has changed, does not prove a certificate for the current dnsNames.
		observed, ok := conditionObservedGeneration(conditionMap)
		if (ok && observed < generation) || (!ok && generation > 1) {
			continue
		}
		status.ready = true
	}
	return status, nil
}

func conditionObservedGeneration(condition map[string]any) (int64, bool) {
	switch value := condition["observedGeneration"].(type) {
	case int64:
		return value, true
	case int:
		return int64(value), true
	case float64:
		return int64(value), true
	default:
		return 0, false
	}
}

func readCertificateTime(certificate *unstructured.Unstructured, field string) (*time.Time, error) {
	value, found, err := unstructured.NestedString(certificate.Object, "status", field)
	if err != nil {
		return nil, fmt.Errorf("read cert-manager certificate %s: %w", field, err)
	}
	if !found || value == "" {
		return nil, nil
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil, fmt.Errorf("parse cert-manager certificate %s: %w", field, err)
	}
	return &parsed, nil
}

// certificateCoversHost matches host against the requested names, with a
// leading wildcard label matching exactly one label as in TLS.
func certificateCoversHost(dnsNames []string, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if host == "" {
		return false
	}
	for _, name := range dnsNames {
		name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
		if name == host {
			return true
		}
		if suffix, ok := strings.CutPrefix(name, "*."); ok {
			if _, parent, found := strings.Cut(host, "."); found && parent == suffix {
				return true
			}
		}
	}
	return false
}
