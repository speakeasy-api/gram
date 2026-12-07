package k8s

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const ingressTestNamespace = "gram-test"

func newIngressProvisioner(t *testing.T) (CustomDomainProvisioner, *fake.Clientset) {
	t.Helper()
	cs := fake.NewSimpleClientset()
	clients := &KubernetesClients{
		Clientset:            cs,
		DynamicClient:        dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"}),
		namespace:            ingressTestNamespace,
		mcpBackendService:    "custom-domain-mcp",
		serverBackendService: "custom-domain-server",
		logger:               testenv.NewLogger(t),
		enabled:              true,
	}
	return clients.Provisioner(ProvisionerKindIngress), cs
}

func TestIngressProvisioner_Kind(t *testing.T) {
	t.Parallel()
	p, _ := newIngressProvisioner(t)
	require.Equal(t, ProvisionerKindIngress, p.Kind())
}

func TestIngressProvisioner_GeneratedRouteBackendTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	provisioner, cs := newIngressProvisioner(t)
	domain := "routes.example.com"
	rootTarget := "/mcp/default"

	result, err := provisioner.Apply(ctx, RouteConfig{Domain: domain, RootTarget: &rootTarget})
	require.NoError(t, err)

	rootName, err := RootIngressName(result.ResourceName)
	require.NoError(t, err)
	wellKnownRootName, err := WellKnownRootIngressName(result.ResourceName)
	require.NoError(t, err)

	tests := []struct {
		name  string
		paths []networkingv1.HTTPIngressPath
	}{
		{
			name: result.ResourceName,
			paths: []networkingv1.HTTPIngressPath{
				expectedIngressPath("/mcp", networkingv1.PathTypePrefix, "custom-domain-mcp"),
				expectedIngressPath("/oauth", networkingv1.PathTypePrefix, "custom-domain-mcp"),
				expectedIngressPath("/shared/skills", networkingv1.PathTypePrefix, "custom-domain-server"),
				expectedIngressPath("/.well-known/openai-apps-challenge", networkingv1.PathTypeExact, "custom-domain-mcp"),
				expectedIngressPath(`/\.well-known/oauth-authorization-server/mcp(/.*)?`, networkingv1.PathTypeImplementationSpecific, "custom-domain-mcp"),
				expectedIngressPath(`/\.well-known/oauth-protected-resource/mcp(/.*)?`, networkingv1.PathTypeImplementationSpecific, "custom-domain-mcp"),
			},
		},
		{
			name: rootName,
			paths: []networkingv1.HTTPIngressPath{
				expectedIngressPath("/$", networkingv1.PathTypeImplementationSpecific, "custom-domain-mcp"),
			},
		},
		{
			name: wellKnownRootName,
			paths: []networkingv1.HTTPIngressPath{
				expectedIngressPath(`/\.well-known/(oauth-protected-resource|oauth-authorization-server)$`, networkingv1.PathTypeImplementationSpecific, "custom-domain-mcp"),
			},
		},
	}

	ingresses, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, ingresses.Items, len(tests), "unexpected generated ingress")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, tt.name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Len(t, ingress.Spec.Rules, 1)
			require.Equal(t, domain, ingress.Spec.Rules[0].Host)
			require.NotNil(t, ingress.Spec.Rules[0].HTTP)
			require.Equal(t, tt.paths, ingress.Spec.Rules[0].HTTP.Paths)
		})
	}
}

func expectedIngressPath(path string, pathType networkingv1.PathType, backendService string) networkingv1.HTTPIngressPath {
	return networkingv1.HTTPIngressPath{
		Path:     path,
		PathType: &pathType,
		Backend: networkingv1.IngressBackend{
			Service: &networkingv1.IngressServiceBackend{
				Name: backendService,
				Port: networkingv1.ServiceBackendPort{Number: 80},
			},
		},
	}
}

func TestIngressProvisioner_Setup_CreateNew(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "test.example.com"

	result, err := p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: nil})
	require.NoError(t, err)

	expectedName, err := SanitizeDomainForK8sName(domain)
	require.NoError(t, err)
	expectedSecret, err := TLSSecretNameForDomain(domain)
	require.NoError(t, err)

	require.Equal(t, expectedName, result.ResourceName)
	require.Equal(t, expectedSecret, result.SecretName)

	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, expectedName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, ingressTestNamespace, ingress.Namespace)
	require.Equal(t, expectedName, ingress.Name)
	require.Equal(t, domain, ingress.Labels["custom-domain"])
	require.Len(t, ingress.Spec.TLS, 1)
	require.Equal(t, expectedSecret, ingress.Spec.TLS[0].SecretName)
	require.Equal(t, "gram-letsencrypt", ingress.Annotations["cert-manager.io/cluster-issuer"])
	require.Equal(t, "Always", ingress.Annotations["cert-manager.io/private-key-rotation-policy"])
	require.Contains(t, ingress.Spec.Rules[0].HTTP.Paths, networkingv1.HTTPIngressPath{
		Path:     "/.well-known/openai-apps-challenge",
		PathType: new(networkingv1.PathTypeExact),
		Backend: networkingv1.IngressBackend{
			Service: &networkingv1.IngressServiceBackend{
				Name: "custom-domain-mcp",
				Port: networkingv1.ServiceBackendPort{Number: 80},
			},
			Resource: nil,
		},
	})
	pathTypePrefix := networkingv1.PathTypePrefix
	require.Contains(t, ingress.Spec.Rules[0].HTTP.Paths, networkingv1.HTTPIngressPath{
		Path:     "/shared/skills",
		PathType: &pathTypePrefix,
		Backend: networkingv1.IngressBackend{
			Service: &networkingv1.IngressServiceBackend{
				Name: "custom-domain-server",
				Port: networkingv1.ServiceBackendPort{Number: 80},
			},
			Resource: nil,
		},
	})
}

func TestIngressProvisioner_Setup_WithAllowlist_SetsAnnotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "allow.example.com"

	result, err := p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: []string{"1.2.3.4", "10.0.0.0/8"}, RootTarget: nil})
	require.NoError(t, err)

	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "1.2.3.4,10.0.0.0/8", ingress.Annotations["nginx.ingress.kubernetes.io/whitelist-source-range"])
}

func TestIngressProvisioner_Setup_EmptyAllowlist_RemovesAnnotation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "clear.example.com"

	// Provision with a restriction, then re-apply with an empty allowlist.
	_, err := p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: []string{"1.2.3.4"}, RootTarget: nil})
	require.NoError(t, err)

	result, err := p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: nil})
	require.NoError(t, err)

	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	_, ok := ingress.Annotations["nginx.ingress.kubernetes.io/whitelist-source-range"]
	require.False(t, ok, "whitelist annotation must be removed when allowlist is empty")
}

func TestIngressProvisioner_Setup_UpdateExisting(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "update.example.com"

	_, err := p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: nil})
	require.NoError(t, err)

	_, err = p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: nil})
	require.NoError(t, err)

	expectedName, err := SanitizeDomainForK8sName(domain)
	require.NoError(t, err)

	ingresses, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, ingresses.Items, 1)
	require.Equal(t, expectedName, ingresses.Items[0].Name)
}

func TestIngressProvisioner_Apply_RootIngressLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "root.example.com"
	target := "/mcp/default"

	result, err := p.Apply(ctx, RouteConfig{
		Domain:      domain,
		IPAllowlist: []string{"1.2.3.4"},
		RootTarget:  &target,
	})
	require.NoError(t, err)

	rootName, err := RootIngressName(result.ResourceName)
	require.NoError(t, err)
	rootIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, customDomainRoleRoot, rootIngress.Labels[customDomainRoleKey])
	require.Equal(t, target, rootIngress.Annotations["nginx.ingress.kubernetes.io/rewrite-target"])
	require.Equal(t, "true", rootIngress.Annotations["nginx.ingress.kubernetes.io/use-regex"])
	require.Equal(t, "15m", rootIngress.Annotations["nginx.ingress.kubernetes.io/proxy-body-size"])
	require.Equal(t, "1.2.3.4", rootIngress.Annotations["nginx.ingress.kubernetes.io/whitelist-source-range"])
	require.NotContains(t, rootIngress.Annotations, "cert-manager.io/cluster-issuer")
	require.Len(t, rootIngress.Spec.Rules, 1)
	require.Len(t, rootIngress.Spec.Rules[0].HTTP.Paths, 1)
	require.Equal(t, "/$", rootIngress.Spec.Rules[0].HTTP.Paths[0].Path)
	require.Equal(t, networkingv1.PathTypeImplementationSpecific, *rootIngress.Spec.Rules[0].HTTP.Paths[0].PathType)
	require.Equal(t, result.SecretName, rootIngress.Spec.TLS[0].SecretName)

	wellKnownRootName, err := WellKnownRootIngressName(result.ResourceName)
	require.NoError(t, err)
	wellKnownRootIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, customDomainRoleWellKnownRoot, wellKnownRootIngress.Labels[customDomainRoleKey])
	require.Equal(t, "/.well-known/$1"+target, wellKnownRootIngress.Annotations["nginx.ingress.kubernetes.io/rewrite-target"])
	require.Equal(t, "true", wellKnownRootIngress.Annotations["nginx.ingress.kubernetes.io/use-regex"])
	require.Equal(t, "15m", wellKnownRootIngress.Annotations["nginx.ingress.kubernetes.io/proxy-body-size"])
	require.Equal(t, "1.2.3.4", wellKnownRootIngress.Annotations["nginx.ingress.kubernetes.io/whitelist-source-range"])
	require.NotContains(t, wellKnownRootIngress.Annotations, "cert-manager.io/cluster-issuer")
	require.Len(t, wellKnownRootIngress.Spec.Rules, 1)
	require.Len(t, wellKnownRootIngress.Spec.Rules[0].HTTP.Paths, 1)
	require.Equal(t, `/\.well-known/(oauth-protected-resource|oauth-authorization-server)$`, wellKnownRootIngress.Spec.Rules[0].HTTP.Paths[0].Path)
	require.Equal(t, networkingv1.PathTypeImplementationSpecific, *wellKnownRootIngress.Spec.Rules[0].HTTP.Paths[0].PathType)
	require.Equal(t, result.SecretName, wellKnownRootIngress.Spec.TLS[0].SecretName)

	renamedTarget := "/mcp/renamed"
	_, err = p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: &renamedTarget})
	require.NoError(t, err)
	rootIngress, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, renamedTarget, rootIngress.Annotations["nginx.ingress.kubernetes.io/rewrite-target"])
	require.NotContains(t, rootIngress.Annotations, "nginx.ingress.kubernetes.io/whitelist-source-range")
	wellKnownRootIngress, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "/.well-known/$1"+renamedTarget, wellKnownRootIngress.Annotations["nginx.ingress.kubernetes.io/rewrite-target"])
	require.NotContains(t, wellKnownRootIngress.Annotations, "nginx.ingress.kubernetes.io/whitelist-source-range")

	_, err = p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: nil})
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
}

func TestIngressProvisioner_Get_Found(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _ := newIngressProvisioner(t)
	domain := "get.example.com"

	result, err := p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: nil})
	require.NoError(t, err)

	require.NoError(t, p.Get(ctx, result.ResourceName))
}

func TestIngressProvisioner_Get_NotFound(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _ := newIngressProvisioner(t)

	err := p.Get(ctx, "nonexistent-ingress")
	require.Error(t, err)
}

func TestIngressProvisioner_Delete(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "delete.example.com"
	target := "/mcp/default"

	result, err := p.Apply(ctx, RouteConfig{Domain: domain, IPAllowlist: nil, RootTarget: &target})
	require.NoError(t, err)

	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      result.SecretName,
			Namespace: ingressTestNamespace,
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	owner := ResourceOwner{Domain: domain}
	require.NoError(t, p.Delete(ctx, result.ResourceName, result.SecretName, owner))
	require.NoError(t, p.Delete(ctx, result.ResourceName, result.SecretName, owner))

	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	rootName, err := RootIngressName(result.ResourceName)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	wellKnownRootName, err := WellKnownRootIngressName(result.ResourceName)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))

	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, result.SecretName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}
func TestIngressProvisioner_Delete_MissingResourcesIsNoop(t *testing.T) {
	t.Parallel()
	p, _ := newIngressProvisioner(t)

	// Models a retry after the previous attempt already deleted both resources.
	require.NoError(t, p.Delete(t.Context(), "never-created", "never-created-tls", ResourceOwner{Domain: "never-created.example.com"}))
}

func TestIngressProvisioner_Delete_EmptySecretNameSkipsSecret(t *testing.T) {
	t.Parallel()
	p, cs := newIngressProvisioner(t)

	result, err := p.Apply(t.Context(), RouteConfig{Domain: "nosecret.example.com", IPAllowlist: nil, RootTarget: nil})
	require.NoError(t, err)

	require.NoError(t, p.Delete(t.Context(), result.ResourceName, "", ResourceOwner{Domain: "nosecret.example.com"}))

	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(t.Context(), result.ResourceName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}

func TestIngressProvisioner_DistinctHostnamesAreIsolated(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)

	firstID := uuid.New()
	secondID := uuid.New()
	first, err := p.Apply(ctx, RouteConfig{CustomDomainID: firstID, Domain: "a.b.example"})
	require.NoError(t, err)
	second, err := p.Apply(ctx, RouteConfig{CustomDomainID: secondID, Domain: "a-b.example"})
	require.NoError(t, err)

	require.NotEqual(t, first.ResourceName, second.ResourceName)
	require.NotEqual(t, first.SecretName, second.SecretName)

	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: first.SecretName, Namespace: ingressTestNamespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: second.SecretName, Namespace: ingressTestNamespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, p.Delete(ctx, second.ResourceName, second.SecretName, ResourceOwner{
		CustomDomainID: secondID,
		Domain:         "a-b.example",
	}))

	firstIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, first.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "a.b.example", firstIngress.Spec.Rules[0].Host)
	require.Equal(t, firstID.String(), firstIngress.Annotations[customDomainIDAnnotationKey])
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, first.SecretName, metav1.GetOptions{})
	require.NoError(t, err)

	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, second.ResourceName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, second.SecretName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}

func TestIngressProvisioner_OwnershipChecksPreventCrossDomainOverwriteAndDelete(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)

	ownerID := uuid.New()
	otherID := uuid.New()
	target := "/mcp/default"
	result, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: ownerID,
		Domain:         "a.b.example",
		RootTarget:     &target,
	})
	require.NoError(t, err)

	certPEM := newCertificatePEM(t, "a.b.example", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(24*time.Hour))
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: result.SecretName, Namespace: ingressTestNamespace},
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	// Different domain targeting the same resource name must be rejected on Apply.
	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: otherID,
		Domain:         "a-b.example",
		ResourceName:   result.ResourceName,
		SecretName:     result.SecretName,
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	// Same domain with a different CustomDomainID must be rejected on Apply.
	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: otherID,
		Domain:         "a.b.example",
		ResourceName:   result.ResourceName,
		SecretName:     result.SecretName,
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	// Different domain or different CustomDomainID must be rejected on Delete.
	err = p.Delete(ctx, result.ResourceName, result.SecretName, ResourceOwner{
		CustomDomainID: otherID,
		Domain:         "a-b.example",
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	err = p.Delete(ctx, result.ResourceName, result.SecretName, ResourceOwner{
		CustomDomainID: otherID,
		Domain:         "a.b.example",
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	// Even when targeting only the TLS secret with a non-existent ingress name,
	// ownership checks refuse to delete a secret belonging to another domain.
	err = p.Delete(ctx, "missing-ingress", result.SecretName, ResourceOwner{
		CustomDomainID: otherID,
		Domain:         "a-b.example",
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	// Original ingress and secret remain intact.
	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "a.b.example", ingress.Spec.Rules[0].Host)
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, result.SecretName, metav1.GetOptions{})
	require.NoError(t, err)
}

func TestIngressProvisioner_ApplyRefusesUnmanagedIngress(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)

	_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "preexisting-unmanaged",
			Namespace: ingressTestNamespace,
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: uuid.New(),
		Domain:         "unmanaged.example.com",
		ResourceName:   "preexisting-unmanaged",
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)
}

func TestIngressProvisioner_PreservesPersistedNamesAndIsolatesNewHashedNames(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)

	// Seed a managed Ingress using a persisted resource name without ownership
	// annotations.
	_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "a-b-example",
			Namespace: ingressTestNamespace,
			Labels: map[string]string{
				managedByLabelKey:    managedByLabelValue,
				customDomainLabelKey: "a.b.example",
				customDomainRoleKey:  customDomainRoleMain,
			},
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: "a.b.example"}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	existingID := uuid.New()
	updated, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: existingID,
		Domain:         "a.b.example",
		ResourceName:   "a-b-example",
		SecretName:     "a-b-example-tls",
		IPAllowlist:    []string{"1.2.3.4"},
	})
	require.NoError(t, err)
	require.Equal(t, "a-b-example", updated.ResourceName)
	require.Equal(t, "a-b-example-tls", updated.SecretName)

	existingIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, "a-b-example", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, existingID.String(), existingIngress.Annotations[customDomainIDAnnotationKey])
	require.Equal(t, "1.2.3.4", existingIngress.Annotations["nginx.ingress.kubernetes.io/whitelist-source-range"])

	// A distinct domain derives its own resource name and secret name, leaving
	// the existing ingress untouched.
	newID := uuid.New()
	created, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: newID,
		Domain:         "a-b.example",
	})
	require.NoError(t, err)
	require.NotEqual(t, updated.ResourceName, created.ResourceName)
	require.NotEqual(t, updated.SecretName, created.SecretName)

	ingresses, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, ingresses.Items, 2)
}

func TestIngressProvisioner_DeletesUnannotatedExistingIngressesAndSecret(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)

	// Seed pre-existing managed primary and secondary Ingresses that carry only
	// the managed-by and custom-domain labels (no ownership annotations), plus
	// their TLS Secret.
	for _, item := range []struct {
		name string
		role string
	}{
		{name: "a-b-example", role: customDomainRoleMain},
		{name: "a-b-example-root", role: customDomainRoleRoot},
		{name: "a-b-example-wellknown-root", role: customDomainRoleWellKnownRoot},
	} {
		_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      item.name,
				Namespace: ingressTestNamespace,
				Labels: map[string]string{
					managedByLabelKey:    managedByLabelValue,
					customDomainLabelKey: "a.b.example",
					customDomainRoleKey:  item.role,
				},
			},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{{Host: "a.b.example"}},
				TLS:   []networkingv1.IngressTLS{{Hosts: []string{"a.b.example"}, SecretName: "a-b-example-tls"}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	certPEM := newCertificatePEM(t, "a.b.example", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(24*time.Hour))
	_, err := cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "a-b-example-tls", Namespace: ingressTestNamespace},
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "a.b.example"}

	// First Apply with RootTarget == nil adopts and stamps the primary Ingress
	// and deletes the unannotated secondary Ingresses.
	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: owner.CustomDomainID,
		Domain:         owner.Domain,
		ResourceName:   "a-b-example",
		SecretName:     "a-b-example-tls",
		RootTarget:     nil,
	})
	require.NoError(t, err)

	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, "a-b-example-root", metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, "a-b-example-wellknown-root", metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))

	// Re-seed an unannotated primary Ingress to also test direct Delete before
	// any post-deploy Apply has stamped custom-domain-id.
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "a-b-example",
			Namespace: ingressTestNamespace,
			Labels: map[string]string{
				managedByLabelKey:    managedByLabelValue,
				customDomainLabelKey: "a.b.example",
				customDomainRoleKey:  customDomainRoleMain,
			},
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: "a.b.example"}},
			TLS:   []networkingv1.IngressTLS{{Hosts: []string{"a.b.example"}, SecretName: "a-b-example-tls"}},
		},
	}, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.NoError(t, p.Delete(ctx, "a-b-example", "a-b-example-tls", owner))

	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, "a-b-example", metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, "a-b-example-tls", metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}

func TestIngressProvisioner_RefusesAmbiguousPreAnnotationObjects(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	t.Run("new domain row refuses to adopt unannotated ingress on name match alone", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)
		derivedName, err := SanitizeDomainForK8sName("adopt.example.com")
		require.NoError(t, err)

		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      derivedName,
				Namespace: ingressTestNamespace,
				Labels: map[string]string{
					managedByLabelKey:    managedByLabelValue,
					customDomainLabelKey: "adopt.example.com",
				},
			},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{{Host: "adopt.example.com"}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		// ResourceName is empty (not stored on this domain row): must refuse on
		// both Apply and Delete of the derived hashed name.
		ownerID := uuid.New()
		_, err = p.Apply(ctx, RouteConfig{
			CustomDomainID: ownerID,
			Domain:         "adopt.example.com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		err = p.Delete(ctx, derivedName, "", ResourceOwner{
			CustomDomainID: ownerID,
			Domain:         "adopt.example.com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)
	})

	t.Run("stored name refuses managed ingress without domain label or host rule", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)

		_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ambiguous-example-com",
				Namespace: ingressTestNamespace,
				Labels: map[string]string{
					managedByLabelKey: managedByLabelValue,
				},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = p.Apply(ctx, RouteConfig{
			CustomDomainID: uuid.New(),
			Domain:         "ambiguous.example.com",
			ResourceName:   "ambiguous-example-com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		err = p.Delete(ctx, "ambiguous-example-com", "", ResourceOwner{
			CustomDomainID: uuid.New(),
			Domain:         "ambiguous.example.com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)
	})

	t.Run("stored name refuses managed ingress with conflicting label and host rule", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)

		_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "conflict-example-com",
				Namespace: ingressTestNamespace,
				Labels: map[string]string{
					managedByLabelKey:    managedByLabelValue,
					customDomainLabelKey: "conflict.example.com",
				},
			},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{{Host: "other.example.com"}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = p.Apply(ctx, RouteConfig{
			CustomDomainID: uuid.New(),
			Domain:         "conflict.example.com",
			ResourceName:   "conflict-example-com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)
	})

	t.Run("delete refuses unreferenced secret without verifiable ownership", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)

		_, err := cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ambiguous-secret-tls",
				Namespace: ingressTestNamespace,
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		err = p.Delete(ctx, "missing-ingress", "ambiguous-secret-tls", ResourceOwner{
			CustomDomainID: uuid.New(),
			Domain:         "ambiguous.example.com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, "ambiguous-secret-tls", metav1.GetOptions{})
		require.NoError(t, err)
	})
}

func TestIngressProvisioner_ApplyRejectsConflictingTLSSecretTarget(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	t.Run("secret claimed by another ingress", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)

		_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "other-ingress",
				Namespace: ingressTestNamespace,
			},
			Spec: networkingv1.IngressSpec{
				TLS: []networkingv1.IngressTLS{{Hosts: []string{"other.example.com"}, SecretName: "shared-tls"}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = p.Apply(ctx, RouteConfig{
			CustomDomainID: uuid.New(),
			Domain:         "mine.example.com",
			SecretName:     "shared-tls",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		derivedName, err := SanitizeDomainForK8sName("mine.example.com")
		require.NoError(t, err)
		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, derivedName, metav1.GetOptions{})
		require.True(t, k8serrors.IsNotFound(err), "conflicting secret target must abort before writing the ingress")
	})

	t.Run("secret holds certificate for another domain", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)

		certPEM := newCertificatePEM(t, "other.example.com", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(24*time.Hour))
		_, err := cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "other-cert-tls", Namespace: ingressTestNamespace},
			Data:       map[string][]byte{corev1.TLSCertKey: certPEM},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = p.Apply(ctx, RouteConfig{
			CustomDomainID: uuid.New(),
			Domain:         "mine.example.com",
			SecretName:     "other-cert-tls",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)
	})
}

func TestIngressProvisioner_DeletePreservesSecretUsedByUnmanagedIngressOrOtherCert(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	t.Run("secret still referenced by unmanaged ingress", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)
		ownerID := uuid.New()

		result, err := p.Apply(ctx, RouteConfig{
			CustomDomainID: ownerID,
			Domain:         "owned.example.com",
		})
		require.NoError(t, err)

		_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: result.SecretName, Namespace: ingressTestNamespace},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "unmanaged-consumer",
				Namespace: ingressTestNamespace,
			},
			Spec: networkingv1.IngressSpec{
				TLS: []networkingv1.IngressTLS{{Hosts: []string{"other.example.com"}, SecretName: result.SecretName}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		err = p.Delete(ctx, result.ResourceName, result.SecretName, ResourceOwner{
			CustomDomainID: ownerID,
			Domain:         "owned.example.com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
		require.True(t, k8serrors.IsNotFound(err), "verified primary ingress must still be removed when secret is preserved")
		_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, result.SecretName, metav1.GetOptions{})
		require.NoError(t, err)
	})

	t.Run("primary reference does not override contradicting certificate hostname", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)
		ownerID := uuid.New()

		result, err := p.Apply(ctx, RouteConfig{
			CustomDomainID: ownerID,
			Domain:         "owned.example.com",
		})
		require.NoError(t, err)

		otherCertPEM := newCertificatePEM(t, "other.example.com", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(24*time.Hour))
		_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: result.SecretName, Namespace: ingressTestNamespace},
			Data:       map[string][]byte{corev1.TLSCertKey: otherCertPEM},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		err = p.Delete(ctx, result.ResourceName, result.SecretName, ResourceOwner{
			CustomDomainID: ownerID,
			Domain:         "owned.example.com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
		require.True(t, k8serrors.IsNotFound(err), "verified primary ingress must still be removed when secret is preserved")
		_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, result.SecretName, metav1.GetOptions{})
		require.NoError(t, err)
	})
}

func TestIngressProvisioner_DeleteRetrySucceedsAfterTransientSecretDeleteError(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	ownerID := uuid.New()

	// Seed a pre-existing unannotated Ingress and Secret whose only initial
	// ownership evidence is the primary Ingress's TLS reference.
	_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "retry-example-com",
			Namespace: ingressTestNamespace,
			Labels: map[string]string{
				managedByLabelKey:    managedByLabelValue,
				customDomainLabelKey: "retry.example.com",
				customDomainRoleKey:  customDomainRoleMain,
			},
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: "retry.example.com"}},
			TLS:   []networkingv1.IngressTLS{{Hosts: []string{"retry.example.com"}, SecretName: "retry-example-com-tls"}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "retry-example-com-tls", Namespace: ingressTestNamespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	failedOnce := false
	cs.PrependReactor("delete", "secrets", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		if !failedOnce {
			failedOnce = true
			return true, nil, errors.New("transient secret delete error")
		}
		return false, nil, nil
	})

	owner := ResourceOwner{CustomDomainID: ownerID, Domain: "retry.example.com"}
	require.Error(t, p.Delete(ctx, "retry-example-com", "retry-example-com-tls", owner))

	// Primary Ingress is already gone, and the Secret retains the stamped
	// ownership provenance so the retry cleans it up.
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, "retry-example-com", metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	require.NoError(t, p.Delete(ctx, "retry-example-com", "retry-example-com-tls", owner))

	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, "retry-example-com-tls", metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}

// refuseSecretVerb makes the fake API server answer verb on Secrets with
// refusal, the way the real one does when it rejects a call for good.
func refuseSecretVerb(cs *fake.Clientset, verb string, refusal error) {
	cs.PrependReactor(verb, "secrets", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, refusal
	})
}

// forbidSecretVerb makes the fake API server refuse verb on Secrets the way
// RBAC does for a role that does not grant it.
func forbidSecretVerb(cs *fake.Clientset, verb string) {
	refuseSecretVerb(cs, verb, k8serrors.NewForbidden(corev1.Resource("secrets"), "", fmt.Errorf("role does not grant %s on secrets", verb)))
}

func TestIngressProvisioner_DeleteRemovesRouteAndSecretWhenStampIsRefused(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string

		// refusal is the API server's answer to the ownership annotation write.
		refusal error
	}{
		{
			name:    "role does not grant update",
			refusal: k8serrors.NewForbidden(corev1.Resource("secrets"), "", errors.New("role does not grant update on secrets")),
		},
		{
			name:    "stamped secret fails validation",
			refusal: k8serrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Secret").GroupKind(), "", nil),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
			target := "/mcp/target"
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &target})
			require.NoError(t, err)

			primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.NoError(t, err)
			primary.UID = "verified-primary"
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, primary, metav1.UpdateOptions{})
			require.NoError(t, err)

			// cert-manager created the Secret, so it carries no ownership
			// annotations, and its Certificate outlives the Ingress until
			// garbage collection runs. The only ownership evidence is what
			// Delete verifies before it removes the primary Ingress.
			_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: route.SecretName, Namespace: ingressTestNamespace, UID: "issued-secret"},
			}, metav1.CreateOptions{})
			require.NoError(t, err)

			certificate := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
				"metadata": map[string]any{"name": route.SecretName, "namespace": ingressTestNamespace},
				"spec":     map[string]any{"secretName": route.SecretName, "dnsNames": []any{owner.Domain}},
			}}
			certificate.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: networkingv1.SchemeGroupVersion.String(), Kind: "Ingress", Name: route.ResourceName, UID: primary.UID}})
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			provisioner.dynamicClient = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"}, certificate)

			refuseSecretVerb(cs, "update", tc.refusal)

			require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))

			remaining, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			require.Empty(t, remaining.Items)
			_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, route.SecretName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
		})
	}
}

func TestIngressProvisioner_DeleteRetryAfterForbiddenStampVerifiesSecretContents(t *testing.T) {
	t.Parallel()

	domain := "owned.example.com"
	for _, tc := range []struct {
		name string
		data map[string][]byte

		// wantConflict is true when the retry must leave the Secret in place.
		wantConflict bool
	}{
		{
			name: "certificate for the domain",
			data: map[string][]byte{corev1.TLSCertKey: newCertificatePEM(t, domain, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))},
		},
		{
			name:         "no ownership evidence",
			data:         nil,
			wantConflict: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: domain}
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
			require.NoError(t, err)

			_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: route.SecretName, Namespace: ingressTestNamespace},
				Data:       tc.data,
			}, metav1.CreateOptions{})
			require.NoError(t, err)

			forbidSecretVerb(cs, "update")
			failedOnce := false
			cs.PrependReactor("delete", "secrets", func(_ k8stesting.Action) (bool, runtime.Object, error) {
				if !failedOnce {
					failedOnce = true
					return true, nil, errors.New("transient secret delete error")
				}
				return false, nil, nil
			})

			require.Error(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))

			// The primary Ingress is gone and nothing was recorded on the Secret,
			// so the retry can only trust what the Secret itself proves.
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
			unstamped, err := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, route.SecretName, metav1.GetOptions{})
			require.NoError(t, err)
			require.Empty(t, unstamped.Annotations)

			err = p.Delete(ctx, route.ResourceName, route.SecretName, owner)
			_, getErr := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, route.SecretName, metav1.GetOptions{})
			if tc.wantConflict {
				require.ErrorIs(t, err, ErrResourceOwnershipConflict)
				require.NoError(t, getErr)
				return
			}
			require.NoError(t, err)
			require.True(t, k8serrors.IsNotFound(getErr))
		})
	}
}

func TestIngressProvisioner_DeleteRemovesRouteWhenSecretReadIsForbidden(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
	target := "/mcp/target"
	route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &target})
	require.NoError(t, err)

	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: route.SecretName, Namespace: ingressTestNamespace},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	forbidSecretVerb(cs, "get")

	err = p.Delete(ctx, route.ResourceName, route.SecretName, owner)
	require.True(t, k8serrors.IsForbidden(err), "the refused Secret read must still be reported: %v", err)

	remaining, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Empty(t, remaining.Items)

	// The reactor refuses reads through the client, so look in the tracker.
	_, err = cs.Tracker().Get(corev1.SchemeGroupVersion.WithResource("secrets"), ingressTestNamespace, route.SecretName)
	require.NoError(t, err)
}

func TestIngressProvisioner_LongDomainOmitsOverlongLabelAndUsesAnnotation(t *testing.T) {
	t.Parallel()

	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	longDomain := strings.Repeat("a", 55) + ".subdomain.example.com"

	result, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: uuid.New(),
		Domain:         longDomain,
	})
	require.NoError(t, err)
	require.LessOrEqual(t, len(result.ResourceName), 63)
	require.LessOrEqual(t, len(result.SecretName), 63)

	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.NotContains(t, ingress.Labels, customDomainLabelKey)
	require.Equal(t, longDomain, ingress.Annotations[customDomainAnnotationKey])

	clients := &KubernetesClients{Clientset: cs, namespace: ingressTestNamespace, enabled: true}
	managed, err := clients.ListManagedCustomDomainResources(ctx)
	require.NoError(t, err)
	require.Equal(t, []ManagedCustomDomainResource{
		{Kind: ProvisionerKindIngress, Name: result.ResourceName, Domain: longDomain},
	}, managed)
}

func TestIngressProvisioner_ApplyChecksPendingCertificateClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, domain, ownerID string
		wantConflict          bool
	}{
		{name: "other hostname", domain: "other.example.com", wantConflict: true},
		{name: "same hostname", domain: "mine.example.com"},
		{name: "another row", domain: "mine.example.com", ownerID: uuid.NewString(), wantConflict: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			certificate := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
				"metadata": map[string]any{"name": "pending-certificate", "namespace": ingressTestNamespace},
				"spec":     map[string]any{"secretName": "shared-tls", "dnsNames": []any{tc.domain}},
			}}
			if tc.ownerID != "" {
				certificate.SetAnnotations(map[string]string{customDomainIDAnnotationKey: tc.ownerID})
			}
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			provisioner.dynamicClient = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"}, certificate)
			_, err := p.Apply(ctx, RouteConfig{CustomDomainID: uuid.New(), Domain: "mine.example.com", SecretName: "shared-tls"})
			if tc.wantConflict {
				require.ErrorIs(t, err, ErrResourceOwnershipConflict)
			} else {
				require.NoError(t, err)
			}
			ingresses, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			if tc.wantConflict {
				require.Empty(t, ingresses.Items)
			} else {
				require.Len(t, ingresses.Items, 1)
			}
		})
	}
}

func TestIngressProvisioner_DeleteDoesNotDeleteReplacedSecret(t *testing.T) {
	t.Parallel()
	for _, stampForbidden := range []bool{false, true} {
		t.Run(fmt.Sprintf("stamp_forbidden_%t", stampForbidden), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
			result, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
			require.NoError(t, err)
			_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: result.SecretName, Namespace: ingressTestNamespace, UID: "original-secret"}}, metav1.CreateOptions{})
			require.NoError(t, err)
			if stampForbidden {
				forbidSecretVerb(cs, "update")
			}
			cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
				deleteAction, ok := action.(k8stesting.DeleteAction)
				if !ok || deleteAction.GetName() != result.ResourceName {
					return false, nil, nil
				}
				gvr := corev1.SchemeGroupVersion.WithResource("secrets")
				if err := cs.Tracker().Delete(gvr, ingressTestNamespace, result.SecretName); err != nil {
					return true, nil, fmt.Errorf("remove original test secret: %w", err)
				}
				replacement := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: result.SecretName, Namespace: ingressTestNamespace, UID: "replacement-secret"}}
				if err := cs.Tracker().Create(gvr, replacement, ingressTestNamespace); err != nil {
					return true, nil, fmt.Errorf("create replacement test secret: %w", err)
				}
				return false, nil, nil
			})
			require.ErrorIs(t, p.Delete(ctx, result.ResourceName, result.SecretName, owner), ErrResourceOwnershipConflict)
			secret, err := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, result.SecretName, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, "replacement-secret", string(secret.UID))
		})
	}
}

func TestIngressProvisioner_DeleteRetriesMalformedCertificateWithStampedOwner(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
	result, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
	require.NoError(t, err)
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: result.SecretName, Namespace: ingressTestNamespace}, Data: map[string][]byte{corev1.TLSCertKey: []byte("not a certificate")}}, metav1.CreateOptions{})
	require.NoError(t, err)
	failedOnce := false
	cs.PrependReactor("delete", "secrets", func(_ k8stesting.Action) (bool, runtime.Object, error) {
		if !failedOnce {
			failedOnce = true
			return true, nil, errors.New("transient secret delete error")
		}
		return false, nil, nil
	})
	require.Error(t, p.Delete(ctx, result.ResourceName, result.SecretName, owner))
	require.NoError(t, p.Delete(ctx, result.ResourceName, result.SecretName, owner))
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, result.SecretName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}

func TestIngressProvisioner_DeletePreservesIndependentCertificateSecret(t *testing.T) {
	t.Parallel()
	for _, lateClaim := range []bool{false, true} {
		t.Run(fmt.Sprintf("claim_after_primary_delete_%t", lateClaim), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
			require.NoError(t, err)
			secret, err := cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: route.SecretName, Namespace: ingressTestNamespace, UID: "owned-secret"}, Data: map[string][]byte{corev1.TLSCertKey: newCertificatePEM(t, owner.Domain, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))}}, metav1.CreateOptions{})
			require.NoError(t, err)
			certificate := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
				"metadata": map[string]any{"name": "independent-certificate", "namespace": ingressTestNamespace},
				"spec":     map[string]any{"secretName": route.SecretName, "dnsNames": []any{"other.example.com"}},
			}}
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			certificates := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"})
			provisioner.dynamicClient = certificates
			if lateClaim {
				cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
					deletion, ok := action.(k8stesting.DeleteAction)
					if !ok || deletion.GetName() != route.ResourceName {
						return false, nil, nil
					}
					_, err := certificates.Resource(certificateGVR).Namespace(ingressTestNamespace).Create(ctx, certificate, metav1.CreateOptions{})
					if err != nil {
						return true, nil, fmt.Errorf("add late certificate claim: %w", err)
					}
					return false, nil, nil
				})
			} else {
				_, err = certificates.Resource(certificateGVR).Namespace(ingressTestNamespace).Create(ctx, certificate, metav1.CreateOptions{})
				require.NoError(t, err)
			}
			require.ErrorIs(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), ErrResourceOwnershipConflict)
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
			preserved, err := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, route.SecretName, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, secret.UID, preserved.UID)
			require.Equal(t, secret.Data, preserved.Data)
			if !lateClaim {
				require.Equal(t, secret.Annotations, preserved.Annotations)
			}
		})
	}
}

func TestIngressProvisioner_DeleteContinuesPastForeignAuxiliaryIngress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		nameFunc func(string) (string, error)
	}{
		{name: "root", nameFunc: RootIngressName},
		{name: "well-known", nameFunc: WellKnownRootIngressName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
			target := "/mcp/target"
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &target})
			require.NoError(t, err)
			name, err := tc.nameFunc(route.ResourceName)
			require.NoError(t, err)
			foreign, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			foreign.Annotations[customDomainIDAnnotationKey] = uuid.NewString()
			foreign, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, foreign, metav1.UpdateOptions{})
			require.NoError(t, err)
			require.ErrorIs(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), ErrResourceOwnershipConflict)
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
			preserved, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, foreign, preserved)
			remaining, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			require.Len(t, remaining.Items, 1)
		})
	}
}

func TestIngressProvisioner_DeleteCertificateOwnershipAndRetry(t *testing.T) {
	t.Parallel()
	for _, owned := range []bool{false, true} {
		t.Run(fmt.Sprintf("owned_shim_%t", owned), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
			require.NoError(t, err)
			primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.NoError(t, err)
			primary.UID = "verified-primary"
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, primary, metav1.UpdateOptions{})
			require.NoError(t, err)
			_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: route.SecretName, Namespace: ingressTestNamespace, UID: "verified-secret"}}, metav1.CreateOptions{})
			require.NoError(t, err)
			certificate := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
				"metadata": map[string]any{"name": "same-host-certificate", "namespace": ingressTestNamespace},
				"spec":     map[string]any{"secretName": route.SecretName, "dnsNames": []any{owner.Domain}},
			}}
			if owned {
				certificate.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: networkingv1.SchemeGroupVersion.String(), Kind: "Ingress", Name: route.ResourceName, UID: primary.UID}})
			}
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			provisioner.dynamicClient = dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"}, certificate)
			failedOnce := false
			cs.PrependReactor("delete", "secrets", func(_ k8stesting.Action) (bool, runtime.Object, error) {
				if !failedOnce {
					failedOnce = true
					return true, nil, errors.New("transient deletion error")
				}
				return false, nil, nil
			})
			require.Error(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
			secret, err := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, route.SecretName, metav1.GetOptions{})
			require.NoError(t, err)
			if owned {
				require.Equal(t, string(primary.UID), secret.Annotations[customDomainIngressUIDAnnotationKey])
				require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
			} else {
				require.Empty(t, secret.Annotations)
				require.ErrorIs(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), ErrResourceOwnershipConflict)
			}
		})
	}
}

func TestIngressProvisioner_DeletePreservesSecretForUnannotatedAuxiliary(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		nameFunc func(string) (string, error)
	}{
		{name: "root", nameFunc: RootIngressName},
		{name: "well-known", nameFunc: WellKnownRootIngressName},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
			target := "/mcp/target"
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &target})
			require.NoError(t, err)
			name, err := tc.nameFunc(route.ResourceName)
			require.NoError(t, err)
			auxiliary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			delete(auxiliary.Annotations, customDomainIDAnnotationKey)
			auxiliary, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, auxiliary, metav1.UpdateOptions{})
			require.NoError(t, err)
			secret, err := cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: route.SecretName, Namespace: ingressTestNamespace}}, metav1.CreateOptions{})
			require.NoError(t, err)
			require.ErrorIs(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), ErrResourceOwnershipConflict)
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
			preservedAuxiliary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, auxiliary, preservedAuxiliary)
			preservedSecret, err := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, route.SecretName, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, secret, preservedSecret)
		})
	}
}

func TestIngressProvisioner_ClearRootRemovesOwnedDiscoveryPastForeignRoot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	target := "/mcp/previous"
	config := RouteConfig{CustomDomainID: uuid.New(), Domain: "owned.example.com", RootTarget: &target}
	route, err := p.Apply(ctx, config)
	require.NoError(t, err)
	rootName, err := RootIngressName(route.ResourceName)
	require.NoError(t, err)
	discoveryName, err := WellKnownRootIngressName(route.ResourceName)
	require.NoError(t, err)
	foreignRoot, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	foreignRoot.Annotations[customDomainIDAnnotationKey] = uuid.NewString()
	foreignRoot.Spec.TLS = nil
	foreignRoot, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, foreignRoot, metav1.UpdateOptions{})
	require.NoError(t, err)
	config.ResourceName = route.ResourceName
	config.SecretName = route.SecretName
	config.RootTarget = nil
	_, err = p.Apply(ctx, config)
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)
	preservedRoot, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, foreignRoot, preservedRoot)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, discoveryName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}

func TestIngressProvisioner_StampDoesNotExemptChangedPrimary(t *testing.T) {
	t.Parallel()
	for _, replacement := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacement_%t", replacement), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "owned.example.com"}
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
			require.NoError(t, err)
			verified, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.NoError(t, err)
			verified.UID = "verified-primary"
			verified.ResourceVersion = "1"
			current := verified.DeepCopy()
			current.ResourceVersion = "2"
			if replacement {
				current.UID = "replacement-primary"
			}
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, current, metav1.UpdateOptions{})
			require.NoError(t, err)
			secret, err := cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: route.SecretName, Namespace: ingressTestNamespace}}, metav1.CreateOptions{})
			require.NoError(t, err)
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			_, err = provisioner.stampVerifiedSecretOwnership(ctx, route.SecretName, owner, verified)
			require.ErrorIs(t, err, ErrResourceOwnershipConflict)
			preserved, err := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, route.SecretName, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, secret, preserved)
		})
	}
}

func TestIngressProvisioner_PartialLegacyBindingRetainsTLSSecret(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := strings.Repeat("long", 12) + ".legacy.example.com"
	flattened := strings.ReplaceAll(domain, ".", "-")
	resourceName := flattened[:63]
	secretName := flattened + "-tls"
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: domain}
	_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name: resourceName, Namespace: ingressTestNamespace,
			Labels:      map[string]string{managedByLabelKey: managedByLabelValue},
			Annotations: map[string]string{customDomainAnnotationKey: domain, customDomainIDAnnotationKey: owner.CustomDomainID.String()},
		},
		Spec: networkingv1.IngressSpec{
			Rules: []networkingv1.IngressRule{{Host: domain}},
			TLS:   []networkingv1.IngressTLS{{Hosts: []string{domain}, SecretName: secretName}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	secret, err := cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: ingressTestNamespace},
		Data:       map[string][]byte{corev1.TLSCertKey: newCertificatePEM(t, domain, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	result, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: domain, ResourceName: resourceName})
	require.NoError(t, err)
	require.Equal(t, secretName, result.SecretName)
	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, resourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, secretName, ingress.Spec.TLS[0].SecretName)
	preserved, err := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, secretName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, secret, preserved)
	require.NoError(t, p.Delete(ctx, result.ResourceName, result.SecretName, owner))
	_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, secretName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
}

func TestIngressProvisioner_PersistedASCIIHyphenBinding(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"Apply", "Delete"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			domain := "ab--cd.example.com"
			resourceName := "ab--cd-example-com"
			secretName := resourceName + "-tls"
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: domain}
			_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
				ObjectMeta: metav1.ObjectMeta{
					Name: resourceName, Namespace: ingressTestNamespace,
					Labels:      map[string]string{managedByLabelKey: managedByLabelValue, customDomainLabelKey: domain},
					Annotations: map[string]string{customDomainIDAnnotationKey: owner.CustomDomainID.String()},
				},
				Spec: networkingv1.IngressSpec{
					Rules: []networkingv1.IngressRule{{Host: domain}},
					TLS:   []networkingv1.IngressTLS{{Hosts: []string{domain}, SecretName: secretName}},
				},
			}, metav1.CreateOptions{})
			require.NoError(t, err)
			_, err = cs.CoreV1().Secrets(ingressTestNamespace).Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: ingressTestNamespace}}, metav1.CreateOptions{})
			require.NoError(t, err)
			if action == "Apply" {
				result, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: " AB--CD.Example.COM. ", ResourceName: resourceName, SecretName: secretName})
				require.NoError(t, err)
				require.Equal(t, resourceName, result.ResourceName)
				require.Equal(t, secretName, result.SecretName)
				ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, resourceName, metav1.GetOptions{})
				require.NoError(t, err)
				require.Equal(t, domain, ingress.Spec.Rules[0].Host)
				require.Equal(t, secretName, ingress.Spec.TLS[0].SecretName)
				return
			}
			wrongOwnerErr := p.Delete(ctx, resourceName, secretName, ResourceOwner{CustomDomainID: uuid.New(), Domain: domain})
			require.NoError(t, p.Delete(ctx, resourceName, secretName, owner))
			require.ErrorIs(t, wrongOwnerErr, ErrResourceOwnershipConflict)
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, resourceName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
			_, err = cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, secretName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
		})
	}
}
