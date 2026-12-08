package k8s

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"testing"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/stretchr/testify/require"
)

// healthCertificate describes the cert-manager Certificate a health test
// stores. Empty times leave the status field out.
type healthCertificate struct {
	secretName string
	dnsNames   []any
	notBefore  time.Time
	notAfter   time.Time
	ready      *bool
	// generation and observedGeneration are left out of the object when zero.
	generation         int64
	observedGeneration int64
}

func validHealthCertificate(domain, secretName string) healthCertificate {
	ready := true
	now := time.Now().UTC()
	return healthCertificate{
		secretName: secretName,
		dnsNames:   []any{domain},
		notBefore:  now.Add(-24 * time.Hour),
		notAfter:   now.Add(30 * 24 * time.Hour),
		ready:      &ready,

		generation:         0,
		observedGeneration: 0,
	}
}

func TestCheckCustomDomainInfrastructure(t *testing.T) {
	t.Parallel()

	const (
		namespace    = "gram-test"
		domain       = "mcp.example.com"
		resourceName = "mcp-example-com"
		secretName   = "mcp-example-com-tls"
	)
	notReady := false
	now := time.Now().UTC()

	for _, tc := range []struct {
		name      string
		mutate    func(*healthCertificate)
		noCert    bool
		wantIssue CustomDomainInfrastructureIssue
		// wantExpiry is true when the check reports the Certificate's notAfter.
		wantExpiry bool
	}{
		{name: "ready certificate is healthy", wantIssue: "", wantExpiry: true},
		{name: "missing certificate", noCert: true, wantIssue: CustomDomainInfrastructureIssueCertificateMissing},
		{
			name:      "secret name mismatch",
			mutate:    func(c *healthCertificate) { c.secretName = "other-tls" },
			wantIssue: CustomDomainInfrastructureIssueCertificateInvalid,
		},
		{
			name:      "notAfter absent means no usable certificate",
			mutate:    func(c *healthCertificate) { c.notAfter = time.Time{} },
			wantIssue: CustomDomainInfrastructureIssueCertificateMissing,
		},
		{
			name:       "future notBefore",
			mutate:     func(c *healthCertificate) { c.notBefore = now.Add(time.Hour) },
			wantIssue:  CustomDomainInfrastructureIssueCertificateInvalid,
			wantExpiry: true,
		},
		{
			// Expiry uses the worker's clock even when Ready is still True.
			name:       "expired certificate",
			mutate:     func(c *healthCertificate) { c.notAfter = now.Add(-time.Hour) },
			wantIssue:  CustomDomainInfrastructureIssueCertificateExpired,
			wantExpiry: true,
		},
		{
			name:       "hostname not requested",
			mutate:     func(c *healthCertificate) { c.dnsNames = []any{"other.example.com"} },
			wantIssue:  CustomDomainInfrastructureIssueCertificateInvalid,
			wantExpiry: true,
		},
		{
			name:       "wildcard covers hostname",
			mutate:     func(c *healthCertificate) { c.dnsNames = []any{"*.example.com"} },
			wantIssue:  "",
			wantExpiry: true,
		},
		{
			name:       "ready false",
			mutate:     func(c *healthCertificate) { c.ready = &notReady },
			wantIssue:  CustomDomainInfrastructureIssueCertificateNotReady,
			wantExpiry: true,
		},
		{
			name: "ready observed for an older generation",
			mutate: func(c *healthCertificate) {
				c.generation = 2
				c.observedGeneration = 1
			},
			wantIssue:  CustomDomainInfrastructureIssueCertificateNotReady,
			wantExpiry: true,
		},
		{
			name: "ready without observed generation after a spec change",
			mutate: func(c *healthCertificate) {
				c.generation = 2
			},
			wantIssue:  CustomDomainInfrastructureIssueCertificateNotReady,
			wantExpiry: true,
		},
		{
			name: "ready without observed generation on the first spec",
			mutate: func(c *healthCertificate) {
				c.generation = 1
			},
			wantIssue:  "",
			wantExpiry: true,
		},
		{
			name: "ready observed for the current generation",
			mutate: func(c *healthCertificate) {
				c.generation = 2
				c.observedGeneration = 2
			},
			wantIssue:  "",
			wantExpiry: true,
		},
		{
			name:       "ready condition missing",
			mutate:     func(c *healthCertificate) { c.ready = nil },
			wantIssue:  CustomDomainInfrastructureIssueCertificateNotReady,
			wantExpiry: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			certificate := validHealthCertificate(domain, secretName)
			if tc.mutate != nil {
				tc.mutate(&certificate)
			}
			var stored *healthCertificate
			if !tc.noCert {
				stored = &certificate
			}
			clients := newCustomDomainHealthTestClients(t, namespace, resourceName, secretName, stored)

			health, err := clients.CheckCustomDomainInfrastructure(t.Context(), CustomDomainInfrastructureCheck{
				Domain:          domain,
				ResourceName:    resourceName,
				CertSecretName:  secretName,
				ProvisionerKind: ProvisionerKindIngress,
			})

			require.NoError(t, err)
			require.Equal(t, tc.wantIssue, health.Issue)
			if tc.wantExpiry {
				require.NotNil(t, health.CertificateExpiresAt)
				require.WithinDuration(t, certificate.notAfter, *health.CertificateExpiresAt, time.Second)
			} else {
				require.Nil(t, health.CertificateExpiresAt)
			}
		})
	}

	t.Run("missing ingress is unhealthy", func(t *testing.T) {
		t.Parallel()

		clients := &KubernetesClients{
			Clientset:     newGuardedClientset(t),
			DynamicClient: newGuardedCertificateClient(t),
			namespace:     namespace,
			enabled:       true,
		}

		health, err := clients.CheckCustomDomainInfrastructure(t.Context(), CustomDomainInfrastructureCheck{
			Domain:          domain,
			ResourceName:    resourceName,
			CertSecretName:  secretName,
			ProvisionerKind: ProvisionerKindIngress,
		})

		require.NoError(t, err)
		require.Equal(t, CustomDomainInfrastructureIssueResourceMissing, health.Issue)
	})

	t.Run("empty secret name is missing certificate", func(t *testing.T) {
		t.Parallel()

		certificate := validHealthCertificate(domain, secretName)
		clients := newCustomDomainHealthTestClients(t, namespace, resourceName, secretName, &certificate)

		health, err := clients.CheckCustomDomainInfrastructure(t.Context(), CustomDomainInfrastructureCheck{
			Domain:          domain,
			ResourceName:    resourceName,
			CertSecretName:  "",
			ProvisionerKind: ProvisionerKindIngress,
		})

		require.NoError(t, err)
		require.Equal(t, CustomDomainInfrastructureIssueCertificateMissing, health.Issue)
	})

	t.Run("certificate API error is returned", func(t *testing.T) {
		t.Parallel()

		certificate := validHealthCertificate(domain, secretName)
		clients := newCustomDomainHealthTestClients(t, namespace, resourceName, secretName, &certificate)
		dynamicClient, ok := clients.DynamicClient.(*dynamicfake.FakeDynamicClient)
		require.True(t, ok)
		dynamicClient.PrependReactor("get", "certificates", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("certificate API unavailable")
		})

		_, err := clients.CheckCustomDomainInfrastructure(t.Context(), CustomDomainInfrastructureCheck{
			Domain:          domain,
			ResourceName:    resourceName,
			CertSecretName:  secretName,
			ProvisionerKind: ProvisionerKindIngress,
		})

		require.ErrorContains(t, err, "certificate API unavailable")
	})
}

func TestCheckCustomDomainInfrastructureMissingExpectedRootIsUnhealthy(t *testing.T) {
	t.Parallel()

	const (
		namespace    = "gram-test"
		domain       = "mcp.example.com"
		resourceName = "mcp-example-com"
		rootName     = "mcp-example-com-root"
		secretName   = "mcp-example-com-tls"
	)
	certificate := validHealthCertificate(domain, secretName)
	clients := newCustomDomainHealthTestClients(t, namespace, resourceName, secretName, &certificate)

	health, err := clients.CheckCustomDomainInfrastructure(t.Context(), CustomDomainInfrastructureCheck{
		Domain:                    domain,
		ResourceName:              resourceName,
		RootResourceName:          rootName,
		WellKnownRootResourceName: "",
		CertSecretName:            secretName,
		ProvisionerKind:           ProvisionerKindIngress,
	})

	require.NoError(t, err)
	require.Equal(t, CustomDomainInfrastructureIssueResourceMissing, health.Issue)
}

func TestCheckCustomDomainInfrastructureExpectedRootPresentIsHealthy(t *testing.T) {
	t.Parallel()

	const (
		namespace         = "gram-test"
		domain            = "mcp.example.com"
		resourceName      = "mcp-example-com"
		rootName          = "mcp-example-com-root"
		wellKnownRootName = "mcp-example-com-wellknown-root"
		secretName        = "mcp-example-com-tls"
	)
	certificate := validHealthCertificate(domain, secretName)
	expiresAt := certificate.notAfter
	clients := newCustomDomainHealthTestClients(t, namespace, resourceName, secretName, &certificate)
	_, err := clients.Clientset.NetworkingV1().Ingresses(namespace).Create(t.Context(), &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: rootName, Namespace: namespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = clients.Clientset.NetworkingV1().Ingresses(namespace).Create(t.Context(), &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: wellKnownRootName, Namespace: namespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	health, err := clients.CheckCustomDomainInfrastructure(t.Context(), CustomDomainInfrastructureCheck{
		Domain:                    domain,
		ResourceName:              resourceName,
		RootResourceName:          rootName,
		WellKnownRootResourceName: wellKnownRootName,
		CertSecretName:            secretName,
		ProvisionerKind:           ProvisionerKindIngress,
	})

	require.NoError(t, err)
	require.Empty(t, health.Issue)
	require.WithinDuration(t, expiresAt, *health.CertificateExpiresAt, time.Second)
}

func TestCheckCustomDomainInfrastructureMissingExpectedWellKnownRootIsUnhealthy(t *testing.T) {
	t.Parallel()

	const (
		namespace         = "gram-test"
		domain            = "mcp.example.com"
		resourceName      = "mcp-example-com"
		rootName          = "mcp-example-com-root"
		wellKnownRootName = "mcp-example-com-wellknown-root"
		secretName        = "mcp-example-com-tls"
	)
	certificate := validHealthCertificate(domain, secretName)
	clients := newCustomDomainHealthTestClients(t, namespace, resourceName, secretName, &certificate)
	_, err := clients.Clientset.NetworkingV1().Ingresses(namespace).Create(t.Context(), &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: rootName, Namespace: namespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	health, err := clients.CheckCustomDomainInfrastructure(t.Context(), CustomDomainInfrastructureCheck{
		Domain:                    domain,
		ResourceName:              resourceName,
		RootResourceName:          rootName,
		WellKnownRootResourceName: wellKnownRootName,
		CertSecretName:            secretName,
		ProvisionerKind:           ProvisionerKindIngress,
	})

	require.NoError(t, err)
	require.Equal(t, CustomDomainInfrastructureIssueResourceMissing, health.Issue)
}

func TestListManagedCustomDomainResourcesReturnsLabeledResources(t *testing.T) {
	t.Parallel()

	const namespace = "gram-test"
	clientset := newGuardedClientset(t,
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "managed-ingress",
				Namespace: namespace,
				Labels: map[string]string{
					managedByLabelKey:    managedByLabelValue,
					customDomainLabelKey: "managed.example.com",
				},
			},
		},
		&networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "unmanaged-ingress",
				Namespace: namespace,
			},
		},
	)
	clients := &KubernetesClients{
		Clientset: clientset,
		namespace: namespace,
		enabled:   true,
	}

	resources, err := clients.ListManagedCustomDomainResources(t.Context())
	require.NoError(t, err)
	require.ElementsMatch(t, []ManagedCustomDomainResource{
		{Kind: ProvisionerKindIngress, Name: "managed-ingress", Domain: "managed.example.com"},
	}, resources)
}

func TestListManagedCustomDomainResourcesDisabledClientReturnsNothing(t *testing.T) {
	t.Parallel()

	clients := &KubernetesClients{enabled: false}

	resources, err := clients.ListManagedCustomDomainResources(t.Context())
	require.NoError(t, err)
	require.Empty(t, resources)
}

// newCustomDomainHealthTestClients stores the primary Ingress and, when
// certificate is non-nil, the cert-manager Certificate named after secretName.
func newCustomDomainHealthTestClients(t *testing.T, namespace, resourceName, secretName string, certificate *healthCertificate) *KubernetesClients {
	t.Helper()

	ingress := &networkingv1.Ingress{ObjectMeta: metav1.ObjectMeta{Name: resourceName, Namespace: namespace}}
	var objects []runtime.Object
	if certificate != nil {
		status := map[string]any{}
		if !certificate.notBefore.IsZero() {
			status["notBefore"] = certificate.notBefore.Format(time.RFC3339)
		}
		if !certificate.notAfter.IsZero() {
			status["notAfter"] = certificate.notAfter.Format(time.RFC3339)
		}
		if certificate.ready != nil {
			condition := map[string]any{
				"type":   "Ready",
				"status": map[bool]string{true: "True", false: "False"}[*certificate.ready],
			}
			if certificate.observedGeneration != 0 {
				condition["observedGeneration"] = certificate.observedGeneration
			}
			status["conditions"] = []any{condition}
		}
		metadata := map[string]any{"name": secretName, "namespace": namespace}
		if certificate.generation != 0 {
			metadata["generation"] = certificate.generation
		}
		objects = append(objects, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "cert-manager.io/v1",
			"kind":       "Certificate",
			"metadata":   metadata,
			"spec":       map[string]any{"secretName": certificate.secretName, "dnsNames": certificate.dnsNames},
			"status":     status,
		}})
	}

	return &KubernetesClients{
		Clientset:     newGuardedClientset(t, ingress),
		DynamicClient: newGuardedCertificateClient(t, objects...),
		namespace:     namespace,
		enabled:       true,
	}
}

func newCertificatePEM(t *testing.T, domain string, notBefore, expiresAt time.Time) []byte {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    notBefore,
		NotAfter:     expiresAt,
		KeyUsage:     x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
