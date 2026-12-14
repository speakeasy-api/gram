package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/speakeasy-api/gram/server/internal/attr"
	"github.com/speakeasy-api/gram/server/internal/testenv"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

const ingressTestNamespace = "gram-test"

func newIngressProvisioner(t *testing.T) (CustomDomainProvisioner, *fake.Clientset) {
	t.Helper()
	cs := newGuardedClientset(t)
	clients := &KubernetesClients{
		Clientset:            cs,
		DynamicClient:        newGuardedCertificateClient(t),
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

	seedSecret(t, cs, result.SecretName, nil)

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

	requireSecretKept(t, cs, result.SecretName)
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

	seedSecret(t, cs, first.SecretName, nil)
	seedSecret(t, cs, second.SecretName, nil)

	require.NoError(t, p.Delete(ctx, second.ResourceName, second.SecretName, ResourceOwner{
		CustomDomainID: secondID,
		Domain:         "a-b.example",
	}))

	firstIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, first.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "a.b.example", firstIngress.Spec.Rules[0].Host)
	require.Equal(t, firstID.String(), firstIngress.Annotations[customDomainIDAnnotationKey])

	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, second.ResourceName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err))
	requireSecretKept(t, cs, first.SecretName)
	requireSecretKept(t, cs, second.SecretName)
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

	seedSecret(t, cs, result.SecretName, nil)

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

	// A Delete naming only the TLS Secret has no Ingress to remove and never
	// touches the Secret.
	require.NoError(t, p.Delete(ctx, "missing-ingress", result.SecretName, ResourceOwner{
		CustomDomainID: otherID,
		Domain:         "a-b.example",
	}))

	// Original ingress and secret remain intact.
	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "a.b.example", ingress.Spec.Rules[0].Host)
	requireSecretKept(t, cs, result.SecretName)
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

func TestIngressProvisioner_DeletesUnannotatedExistingIngressesAndKeepsSecret(t *testing.T) {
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

	seedSecret(t, cs, "a-b-example-tls", nil)

	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "a.b.example"}

	// First Apply with RootTarget == nil adopts and stamps the primary Ingress
	// and deletes the unannotated secondary Ingresses.
	_, err := p.Apply(ctx, RouteConfig{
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
	requireSecretKept(t, cs, "a-b-example-tls")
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
}

func TestIngressProvisioner_ApplyRejectsConflictingTLSSecretTarget(t *testing.T) {
	t.Parallel()

	ctx := t.Context()

	t.Run("secret claimed by another ingress", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)
		derivedSecret, err := TLSSecretNameForDomain("mine.example.com")
		require.NoError(t, err)

		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "other-ingress",
				Namespace: ingressTestNamespace,
			},
			Spec: networkingv1.IngressSpec{
				TLS: []networkingv1.IngressTLS{{Hosts: []string{"other.example.com"}, SecretName: derivedSecret}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)

		_, err = p.Apply(ctx, RouteConfig{
			CustomDomainID: uuid.New(),
			Domain:         "mine.example.com",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		derivedName, err := SanitizeDomainForK8sName("mine.example.com")
		require.NoError(t, err)
		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, derivedName, metav1.GetOptions{})
		require.True(t, k8serrors.IsNotFound(err), "conflicting secret target must abort before writing the ingress")
	})

	t.Run("stored secret name not derived for the binding", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)
		seedSecret(t, cs, "other-cert-tls", nil)

		_, err := p.Apply(ctx, RouteConfig{
			CustomDomainID: uuid.New(),
			Domain:         "mine.example.com",
			SecretName:     "other-cert-tls",
		})
		require.ErrorIs(t, err, ErrResourceOwnershipConflict)

		ingresses, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
		require.NoError(t, err)
		require.Empty(t, ingresses.Items, "an unexpected secret name must abort before writing the ingress")
		requireSecretKept(t, cs, "other-cert-tls")
	})

	// Apply never reads the Secret. A Secret orphaned by a delete before
	// Certificates owned their Secrets carries the derived name, so the same hostname added again reuses it and
	// cert-manager checks it against the new Certificate.
	t.Run("orphan secret for the same domain is reused", func(t *testing.T) {
		t.Parallel()
		p, cs := newIngressProvisioner(t)
		derivedSecret, err := TLSSecretNameForDomain("mine.example.com")
		require.NoError(t, err)
		certPEM := newCertificatePEM(t, "mine.example.com", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(24*time.Hour))
		seedSecret(t, cs, derivedSecret, map[string][]byte{corev1.TLSCertKey: certPEM})

		result, err := p.Apply(ctx, RouteConfig{
			CustomDomainID: uuid.New(),
			Domain:         "mine.example.com",
		})
		require.NoError(t, err)
		require.Equal(t, derivedSecret, result.SecretName)
		requireSecretKept(t, cs, derivedSecret)
	})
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
			derivedSecret, err := TLSSecretNameForDomain("mine.example.com")
			require.NoError(t, err)
			certificate := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
				"metadata": map[string]any{"name": "pending-certificate", "namespace": ingressTestNamespace},
				"spec":     map[string]any{"secretName": derivedSecret, "dnsNames": []any{tc.domain}},
			}}
			if tc.ownerID != "" {
				certificate.SetAnnotations(map[string]string{customDomainIDAnnotationKey: tc.ownerID})
			}
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			provisioner.dynamicClient = newGuardedCertificateClient(t, certificate)
			_, err = p.Apply(ctx, RouteConfig{CustomDomainID: uuid.New(), Domain: "mine.example.com", SecretName: derivedSecret})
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

func TestIngressProvisioner_DeleteKeepsUnannotatedAuxiliaryAndSecret(t *testing.T) {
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
			seedSecret(t, cs, route.SecretName, nil)
			require.ErrorIs(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), ErrResourceOwnershipConflict)
			_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
			require.True(t, k8serrors.IsNotFound(err))
			preservedAuxiliary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
			require.NoError(t, err)
			require.Equal(t, auxiliary, preservedAuxiliary)
			requireSecretKept(t, cs, route.SecretName)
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
	seedSecret(t, cs, secretName, map[string][]byte{corev1.TLSCertKey: newCertificatePEM(t, domain, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))})
	result, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: domain, ResourceName: resourceName})
	require.NoError(t, err)
	require.Equal(t, secretName, result.SecretName)
	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, resourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, secretName, ingress.Spec.TLS[0].SecretName)
	require.NoError(t, p.Delete(ctx, result.ResourceName, result.SecretName, owner))
	requireIngressGone(t, cs, resourceName)
	requireSecretKept(t, cs, secretName)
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
			seedSecret(t, cs, secretName, nil)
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
			requireSecretKept(t, cs, secretName)
		})
	}
}

func TestIngressProvisioner_DeleteRetryAfterPartialSuccessIsClean(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "retry.example.com"}
	target := "/mcp/target"
	route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &target})
	require.NoError(t, err)
	seedSecret(t, cs, route.SecretName, nil)

	failedOnce := false
	cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
		deletion, ok := action.(k8stesting.DeleteAction)
		if ok && deletion.GetName() == route.ResourceName && !failedOnce {
			failedOnce = true
			return true, nil, errors.New("transient ingress delete error")
		}
		return false, nil, nil
	})

	// The secondary Ingresses go first; the primary delete fails once.
	require.Error(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
	remaining, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, remaining.Items, 1)
	require.Equal(t, route.ResourceName, remaining.Items[0].Name)

	require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
	require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
	remaining, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Empty(t, remaining.Items)
	requireSecretKept(t, cs, route.SecretName)
}

func TestIngressProvisioner_DeleteLogsSecretLeftInPlace(t *testing.T) {
	t.Parallel()
	for _, primaryPresent := range []bool{true, false} {
		t.Run(fmt.Sprintf("primary_present_%t", primaryPresent), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var logs bytes.Buffer
			cs := newGuardedClientset(t)
			clients := &KubernetesClients{
				Clientset:            cs,
				DynamicClient:        newGuardedCertificateClient(t),
				namespace:            ingressTestNamespace,
				mcpBackendService:    "custom-domain-mcp",
				serverBackendService: "custom-domain-server",
				logger:               slog.New(slog.NewJSONHandler(&logs, nil)),
				enabled:              true,
			}
			p := clients.Provisioner(ProvisionerKindIngress)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "orphan.example.com"}
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
			require.NoError(t, err)
			if !primaryPresent {
				// The primary Ingress was removed out of band before Delete ran.
				require.NoError(t, cs.NetworkingV1().Ingresses(ingressTestNamespace).Delete(ctx, route.ResourceName, metav1.DeleteOptions{}))
			}
			logs.Reset()

			require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))

			var found bool
			for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
				var record map[string]any
				require.NoError(t, json.Unmarshal([]byte(line), &record))
				wantMessage := "custom domain tls secret left to garbage collection"
				if !primaryPresent {
					wantMessage = "custom domain tls secret not touched; primary ingress already absent"
				}
				if record["msg"] != wantMessage {
					continue
				}
				found = true
				require.Equal(t, route.SecretName, record[string(attr.SecretNameKey)])
				require.Equal(t, route.ResourceName, record[string(attr.IngressNameKey)])
				require.Equal(t, primaryPresent, record[string(attr.IngressPresentKey)])
			}
			require.True(t, found, "delete must log the secret it leaves behind")
		})
	}
}

func TestIngressProvisioner_DeleteKeepsCleanupPendingWhileAnIngressTerminates(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		nameFunc func(string) (string, error)
	}{
		{name: "primary", nameFunc: func(resourceName string) (string, error) { return resourceName, nil }},
		{name: "root", nameFunc: RootIngressName},
		{name: "well-known", nameFunc: WellKnownRootIngressName},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "held.example.com"}
			rootTarget := "/mcp/default"
			route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &rootTarget})
			require.NoError(t, err)
			heldName, err := tt.nameFunc(route.ResourceName)
			require.NoError(t, err)
			ingressGVR := networkingv1.SchemeGroupVersion.WithResource("ingresses")

			// A finalizer holds one Ingress: the delete is accepted, but the
			// object stays with a deletion timestamp.
			held := true
			cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
				deletion, ok := action.(k8stesting.DeleteAction)
				if !ok || deletion.GetName() != heldName || !held {
					return false, nil, nil
				}
				object, err := cs.Tracker().Get(ingressGVR, ingressTestNamespace, heldName)
				if err != nil {
					return true, nil, fmt.Errorf("get held ingress: %w", err)
				}
				ingress, ok := object.(*networkingv1.Ingress)
				if !ok {
					return true, nil, errors.New("held object is not an ingress")
				}
				terminating := ingress.DeepCopy()
				deletedAt := metav1.Now()
				terminating.DeletionTimestamp = &deletedAt
				terminating.Finalizers = []string{"example.com/hold"}
				if err := cs.Tracker().Update(ingressGVR, terminating, ingressTestNamespace); err != nil {
					return true, nil, fmt.Errorf("hold ingress: %w", err)
				}
				return true, nil, nil
			})

			require.ErrorContains(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), "cleanup is pending")

			// The finalizer completes; the retry succeeds.
			held = false
			require.NoError(t, cs.Tracker().Delete(ingressGVR, ingressTestNamespace, heldName))
			require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
			for _, name := range []string{route.ResourceName, heldName} {
				requireIngressGone(t, cs, name)
			}
		})
	}
}

func TestIngressProvisioner_DeleteWarnsAboutForeignSecretConsumer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var logs bytes.Buffer
	cs := newGuardedClientset(t)
	clients := &KubernetesClients{
		Clientset:            cs,
		DynamicClient:        newGuardedCertificateClient(t),
		namespace:            ingressTestNamespace,
		mcpBackendService:    "custom-domain-mcp",
		serverBackendService: "custom-domain-server",
		logger:               slog.New(slog.NewJSONHandler(&logs, nil)),
		enabled:              true,
	}
	p := clients.Provisioner(ProvisionerKindIngress)
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "shared.example.com"}
	route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
	require.NoError(t, err)

	// An Ingress added by hand after Apply serves the same Secret.
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "hand-made", Namespace: ingressTestNamespace},
		Spec: networkingv1.IngressSpec{
			TLS: []networkingv1.IngressTLS{{Hosts: []string{"other.example.com"}, SecretName: route.SecretName}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)
	logs.Reset()

	// Delete still removes the domain's routes.
	require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
	requireIngressGone(t, cs, route.ResourceName)

	var warned bool
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		if record["msg"] != "another ingress uses the custom domain tls secret that delete leaves to garbage collection" {
			continue
		}
		warned = true
		require.Equal(t, "WARN", record["level"])
		require.Equal(t, "hand-made", record[string(attr.IngressNameKey)])
		require.Equal(t, route.SecretName, record[string(attr.SecretNameKey)])
	}
	require.True(t, warned, "delete must warn about the other ingress")
}

func newLoggedIngressProvisioner(t *testing.T) (CustomDomainProvisioner, *fake.Clientset, *bytes.Buffer) {
	t.Helper()
	var logs bytes.Buffer
	cs := newGuardedClientset(t)
	clients := &KubernetesClients{
		Clientset:            cs,
		DynamicClient:        newGuardedCertificateClient(t),
		namespace:            ingressTestNamespace,
		mcpBackendService:    "custom-domain-mcp",
		serverBackendService: "custom-domain-server",
		logger:               slog.New(slog.NewJSONHandler(&logs, nil)),
		enabled:              true,
	}
	return clients.Provisioner(ProvisionerKindIngress), cs, &logs
}

// loggedMessages returns the log records whose message is msg.
func loggedMessages(t *testing.T, logs *bytes.Buffer, msg string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record))
		if record["msg"] == msg {
			records = append(records, record)
		}
	}
	return records
}

func warnedSecretConsumers(t *testing.T, logs *bytes.Buffer, secretName string) []string {
	t.Helper()
	var names []string
	for _, record := range loggedMessages(t, logs, "another ingress uses the custom domain tls secret that delete leaves to garbage collection") {
		if record[string(attr.SecretNameKey)] == secretName {
			names = append(names, fmt.Sprint(record[string(attr.IngressNameKey)]))
		}
	}
	return names
}

func TestIngressProvisioner_DeleteWarnsAboutOwnedCopyOfPrimary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs, logs := newLoggedIngressProvisioner(t)
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "copy.example.com"}
	route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain})
	require.NoError(t, err)

	// A copy under another name carries the same host, TLS target and
	// ownership metadata. Delete does not remove it, so it must be named.
	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, route.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	survivor := primary.DeepCopy()
	survivor.Name = "survivor"
	survivor.UID = ""
	survivor.ResourceVersion = ""
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, survivor, metav1.CreateOptions{})
	require.NoError(t, err)

	require.NoError(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner))
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, "survivor", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []string{"survivor"}, warnedSecretConsumers(t, logs, route.SecretName))
}

func TestIngressProvisioner_LegacyCleanupWarnsAboutLegacySecretConsumer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs, logs := newLoggedIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)
	_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "survivor", Namespace: ingressTestNamespace},
		Spec: networkingv1.IngressSpec{
			TLS: []networkingv1.IngressTLS{{Hosts: []string{"other.example.com"}, SecretName: legacyTestSecret}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	_, err = p.Apply(ctx, RouteConfig{CustomDomainID: uuid.New(), Domain: legacyTestDomain})
	require.NoError(t, err)
	requireIngressGone(t, cs, legacyTestPrimary)
	require.Equal(t, []string{"survivor"}, warnedSecretConsumers(t, logs, legacyTestSecret))
}

func TestIngressProvisioner_DeleteLogsPrimaryRemovalBeforePendingCleanup(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs, logs := newLoggedIngressProvisioner(t)
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "pending.example.com"}
	rootTarget := "/mcp/default"
	route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &rootTarget})
	require.NoError(t, err)
	rootName, err := RootIngressName(route.ResourceName)
	require.NoError(t, err)

	// A finalizer holds the root Ingress: the delete is accepted, but the
	// object stays.
	cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
		deletion, ok := action.(k8stesting.DeleteAction)
		return ok && deletion.GetName() == rootName, nil, nil
	})
	logs.Reset()

	require.ErrorContains(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), "cleanup is pending")
	records := loggedMessages(t, logs, "custom domain tls secret left to garbage collection")
	require.Len(t, records, 1)
	require.Equal(t, route.SecretName, records[0][string(attr.SecretNameKey)])
	require.Equal(t, true, records[0][string(attr.IngressPresentKey)])
}

func TestIngressProvisioner_DeleteWarnsAboutAuxiliaryIngressItKeeps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs, logs := newLoggedIngressProvisioner(t)
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: "kept-root.example.com"}
	rootTarget := "/mcp/default"
	route, err := p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: owner.Domain, RootTarget: &rootTarget})
	require.NoError(t, err)
	rootName, err := RootIngressName(route.ResourceName)
	require.NoError(t, err)

	// The root Ingress now belongs to another custom domain, so Delete keeps
	// it, but it still serves the Secret the primary's removal collects.
	root, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	root.Annotations[customDomainIDAnnotationKey] = uuid.New().String()
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, root, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.ErrorIs(t, p.Delete(ctx, route.ResourceName, route.SecretName, owner), ErrResourceOwnershipConflict)
	requireIngressGone(t, cs, route.ResourceName)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, []string{rootName}, warnedSecretConsumers(t, logs, route.SecretName))
}

func TestIngressProvisioner_LegacyCleanupWarnsAboutSecretOfOwnedCertificate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs, logs := newLoggedIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)

	// The primary's TLS entries were cleared, but the Certificate it owns
	// still names the Secret, so garbage collection still takes it.
	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, legacyTestPrimary, metav1.GetOptions{})
	require.NoError(t, err)
	primary.Spec.TLS = nil
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, primary, metav1.UpdateOptions{})
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{Name: "survivor", Namespace: ingressTestNamespace},
		Spec: networkingv1.IngressSpec{
			TLS: []networkingv1.IngressTLS{{Hosts: []string{"other.example.com"}, SecretName: legacyTestSecret}},
		},
	}, metav1.CreateOptions{})
	require.NoError(t, err)

	_, err = p.Apply(ctx, RouteConfig{CustomDomainID: uuid.New(), Domain: legacyTestDomain})
	require.NoError(t, err)
	requireIngressGone(t, cs, legacyTestPrimary)
	require.Equal(t, []string{"survivor"}, warnedSecretConsumers(t, logs, legacyTestSecret))
}

func TestIngressProvisioner_Delete_RefusesResourcesOwnedByAnotherClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "reused.example.com"
	oldID := uuid.New()
	replacementID := uuid.New()
	target := "/mcp/default"

	result, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: replacementID,
		Domain:         domain,
		RootTarget:     &target,
	})
	require.NoError(t, err)

	seedSecret(t, cs, result.SecretName, nil)

	// A stale claim delete must leave the replacement owner's ingresses and
	// TLS secret intact.
	err = p.Delete(ctx, result.ResourceName, result.SecretName, ResourceOwner{
		CustomDomainID: oldID,
		Domain:         domain,
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	// A delete without a row ID must also leave a row-annotated ingress and
	// TLS secret intact.
	err = p.Delete(ctx, result.ResourceName, result.SecretName, ResourceOwner{
		Domain: domain,
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	for _, action := range cs.Actions() {
		require.NotEqual(t, "delete", action.GetVerb(), "no resource is deleted for a foreign primary")
	}

	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), primary.Annotations[customDomainIDAnnotationKey])

	rootName, err := RootIngressName(result.ResourceName)
	require.NoError(t, err)
	rootIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), rootIngress.Annotations[customDomainIDAnnotationKey])

	wellKnownRootName, err := WellKnownRootIngressName(result.ResourceName)
	require.NoError(t, err)
	wellKnownRootIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), wellKnownRootIngress.Annotations[customDomainIDAnnotationKey])

	requireSecretKept(t, cs, result.SecretName)
}

func TestIngressProvisioner_Delete_SetsUIDAndResourceVersionPreconditions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "preconditions.example.com"
	domainID := uuid.New()

	result, err := p.Apply(ctx, RouteConfig{CustomDomainID: domainID, Domain: domain})
	require.NoError(t, err)

	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	primary.UID = types.UID("uid-123")
	primary.ResourceVersion = "42"
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, primary, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.NoError(t, p.Delete(ctx, result.ResourceName, "", ResourceOwner{
		CustomDomainID: domainID,
		Domain:         domain,
	}))

	var matched bool
	for _, action := range cs.Actions() {
		deleteAction, ok := action.(k8stesting.DeleteAction)
		if !ok || deleteAction.GetResource().Resource != "ingresses" || deleteAction.GetName() != result.ResourceName {
			continue
		}
		opts := deleteAction.GetDeleteOptions()
		require.NotNil(t, opts.Preconditions)
		require.NotNil(t, opts.Preconditions.UID)
		require.Equal(t, types.UID("uid-123"), *opts.Preconditions.UID)
		require.NotNil(t, opts.Preconditions.ResourceVersion)
		require.Equal(t, "42", *opts.Preconditions.ResourceVersion)
		matched = true
	}
	require.True(t, matched, "expected preconditioned delete action for primary ingress")
}

func TestIngressProvisioner_Apply_RemovesPredecessorRootIngressesDuringHostnameHandoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "handoff.example.com"
	oldID := uuid.New()
	replacementID := uuid.New()
	target := "/mcp/old-root"

	first, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: oldID,
		Domain:         domain,
		RootTarget:     &target,
	})
	require.NoError(t, err)

	// Without the predecessor ID, a replacement owner cannot take over.
	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: replacementID,
		Domain:         domain,
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	// The replacement owner takes over the hostname with no root mapping and
	// identifies oldID as a deleted predecessor.
	second, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: replacementID,
		PredecessorIDs: []uuid.UUID{oldID},
		Domain:         domain,
		RootTarget:     nil,
	})
	require.NoError(t, err)
	require.Equal(t, first.ResourceName, second.ResourceName)
	require.Equal(t, first.SecretName, second.SecretName)

	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, first.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), primary.Annotations[customDomainIDAnnotationKey])

	rootName, err := RootIngressName(first.ResourceName)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err), "obsolete predecessor root ingress must be removed on handoff")

	wellKnownRootName, err := WellKnownRootIngressName(first.ResourceName)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err), "obsolete predecessor well-known root ingress must be removed on handoff")
}

func TestIngressProvisioner_Apply_StalePredecessorCannotModifyOrDeleteReplacementRoutes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "stale-apply.example.com"
	oldID := uuid.New()
	replacementID := uuid.New()
	target := "/mcp/replacement"

	replacementRes, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: replacementID,
		Domain:         domain,
		IPAllowlist:    []string{"10.0.0.0/8"},
		RootTarget:     &target,
	})
	require.NoError(t, err)

	// An in-flight rootless Apply from a stale predecessor does not list
	// replacementID as a predecessor and must not modify or delete the
	// replacement owner's primary or auxiliary ingresses.
	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: oldID,
		Domain:         domain,
		RootTarget:     nil,
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	// Even if auxiliary deletion ran directly for the stale claim, it refuses
	// successor-annotated root ingresses.
	ip, ok := p.(*IngressProvisioner)
	require.True(t, ok)
	rootName, err := RootIngressName(replacementRes.ResourceName)
	require.NoError(t, err)
	wellKnownRootName, err := WellKnownRootIngressName(replacementRes.ResourceName)
	require.NoError(t, err)
	staleOwner := ResourceOwner{CustomDomainID: oldID, Domain: domain}
	err = ip.deleteAuxiliaryIngresses(ctx, []string{rootName, wellKnownRootName}, staleOwner, false, RouteConfig{CustomDomainID: oldID, Domain: domain})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, replacementRes.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), primary.Annotations[customDomainIDAnnotationKey])
	require.Equal(t, "10.0.0.0/8", primary.Annotations["nginx.ingress.kubernetes.io/whitelist-source-range"])

	rootIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), rootIngress.Annotations[customDomainIDAnnotationKey])

	wellKnownRootIngress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), wellKnownRootIngress.Annotations[customDomainIDAnnotationKey])
}

func TestIngressProvisioner_UpsertAuxiliaryIngress_RefusesCreateAfterReplacementTakeover(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "aux-handoff.example.com"
	oldID := uuid.New()
	replacementID := uuid.New()

	// A rootless replacement owns the primary ingress; root ingresses do not exist.
	replacementRes, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: replacementID,
		PredecessorIDs: []uuid.UUID{oldID},
		Domain:         domain,
		RootTarget:     nil,
	})
	require.NoError(t, err)

	ip, ok := p.(*IngressProvisioner)
	require.True(t, ok)
	rootName, err := RootIngressName(replacementRes.ResourceName)
	require.NoError(t, err)
	staleRoot := ip.buildRootIngress(rootName, domain, oldID, replacementRes.SecretName, nil, "/mcp/stale")

	staleOwner := ResourceOwner{CustomDomainID: oldID, Domain: domain}
	err = ip.upsertAuxiliaryIngress(ctx, replacementRes.ResourceName, staleRoot, staleOwner, false, RouteConfig{
		CustomDomainID: oldID,
		Domain:         domain,
	})
	require.ErrorIs(t, err, ErrResourceOwnershipConflict)

	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err), "stale predecessor must not create root ingress after rootless replacement took over")
}

func TestIngressProvisioner_Apply_StalePredecessorResumeAfterRootlessReplacementCreatesNoRootIngresses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "resume-after-handoff.example.com"
	oldID := uuid.New()
	replacementID := uuid.New()
	target := "/mcp/stale-root"

	replacementReconciled := false
	verifyCalls := 0
	_, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: oldID,
		Domain:         domain,
		RootTarget:     &target,
		// The predecessor's Apply resumes after its primary write. Before it
		// resumes, the replacement claim reconciles without root routes and
		// the system of record names the replacement as the hostname owner.
		VerifyOwner: func(ctx context.Context) error {
			verifyCalls++
			if verifyCalls == 1 {
				// The check before the primary write passes.
				return nil
			}
			if !replacementReconciled {
				replacementReconciled = true
				if _, applyErr := p.Apply(ctx, RouteConfig{
					CustomDomainID: replacementID,
					PredecessorIDs: []uuid.UUID{oldID},
					Domain:         domain,
					RootTarget:     nil,
				}); applyErr != nil {
					return fmt.Errorf("apply replacement: %w", applyErr)
				}
			}
			return ErrClaimNotLiveOwner
		},
	})
	require.ErrorIs(t, err, ErrClaimNotLiveOwner)
	require.Equal(t, 2, verifyCalls, "Apply stops at the first failed owner check")

	name, err := SanitizeDomainForK8sName(domain)
	require.NoError(t, err)
	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, replacementID.String(), primary.Annotations[customDomainIDAnnotationKey])

	rootName, err := RootIngressName(name)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err), "stale predecessor must not create a root ingress")

	wellKnownRootName, err := WellKnownRootIngressName(name)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err), "stale predecessor must not create a well-known root ingress")

	for _, action := range cs.Actions() {
		require.NotEqual(t, "delete", action.GetVerb(), "no ingress is deleted in this sequence")
		write, ok := action.(k8stesting.CreateAction)
		if !ok {
			continue
		}
		ingress, ok := write.GetObject().(*networkingv1.Ingress)
		if !ok || ingress.Annotations[customDomainIDAnnotationKey] != oldID.String() {
			continue
		}
		require.Equal(t, customDomainRoleMain, ingress.Labels[customDomainRoleKey], "stale predecessor wrote an auxiliary ingress")
	}
}

func TestIngressProvisioner_Apply_FailedOwnerCheckSkipsAuxiliaryDeletes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "owner-check-delete.example.com"
	ownerID := uuid.New()
	target := "/mcp/owner-root"

	first, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: ownerID,
		Domain:         domain,
		RootTarget:     &target,
	})
	require.NoError(t, err)

	// A rootless Apply whose claim fails the owner check leaves the root
	// ingresses in place even though their annotations match the claim.
	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: ownerID,
		Domain:         domain,
		RootTarget:     nil,
		VerifyOwner:    func(context.Context) error { return ErrClaimNotLiveOwner },
	})
	require.ErrorIs(t, err, ErrClaimNotLiveOwner)

	rootName, err := RootIngressName(first.ResourceName)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	wellKnownRootName, err := WellKnownRootIngressName(first.ResourceName)
	require.NoError(t, err)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, wellKnownRootName, metav1.GetOptions{})
	require.NoError(t, err)
}

func TestIngressProvisioner_Apply_RootlessHandoffWaitsForTerminatingRootIngress(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "terminating-root.example.com"
	predecessorID := uuid.New()
	target := "/mcp/old-root"

	first, err := p.Apply(ctx, RouteConfig{CustomDomainID: predecessorID, Domain: domain, RootTarget: &target})
	require.NoError(t, err)
	rootName, err := RootIngressName(first.ResourceName)
	require.NoError(t, err)
	wellKnownRootName, err := WellKnownRootIngressName(first.ResourceName)
	require.NoError(t, err)

	// A finalizer holds the root Ingress: the delete is accepted, but the
	// object stays.
	held := true
	cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
		deletion, ok := action.(k8stesting.DeleteAction)
		return ok && deletion.GetName() == rootName && held, nil, nil
	})

	config := RouteConfig{
		CustomDomainID: uuid.New(),
		PredecessorIDs: []uuid.UUID{predecessorID},
		Domain:         domain,
	}
	_, err = p.Apply(ctx, config)
	require.ErrorContains(t, err, "cleanup is pending")
	requireIngressGone(t, cs, wellKnownRootName)

	// The finalizer completes; the retry succeeds.
	held = false
	_, err = p.Apply(ctx, config)
	require.NoError(t, err)
	requireIngressGone(t, cs, rootName)
}

func TestIngressProvisioner_Apply_DoesNotAdoptTerminatingIngress(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "terminating-adopt.example.com"
	predecessorID := uuid.New()
	target := "/mcp/old-root"

	first, err := p.Apply(ctx, RouteConfig{CustomDomainID: predecessorID, Domain: domain, RootTarget: &target})
	require.NoError(t, err)
	rootName, err := RootIngressName(first.ResourceName)
	require.NoError(t, err)
	root, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	deletedAt := metav1.Now()
	root.DeletionTimestamp = &deletedAt
	root.Finalizers = []string{"example.com/hold"}
	ingressGVR := networkingv1.SchemeGroupVersion.WithResource("ingresses")
	require.NoError(t, cs.Tracker().Update(ingressGVR, root, ingressTestNamespace))

	newTarget := "/mcp/new-root"
	config := RouteConfig{
		CustomDomainID: uuid.New(),
		PredecessorIDs: []uuid.UUID{predecessorID},
		Domain:         domain,
		RootTarget:     &newTarget,
	}
	_, err = p.Apply(ctx, config)
	require.ErrorContains(t, err, "cleanup is pending")
	held, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, root.Finalizers, held.Finalizers)
	require.Equal(t, predecessorID.String(), held.Annotations[customDomainIDAnnotationKey])

	// The old object disappears; the retry creates the replacement's route.
	require.NoError(t, cs.Tracker().Delete(ingressGVR, ingressTestNamespace, rootName))
	_, err = p.Apply(ctx, config)
	require.NoError(t, err)
	created, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, rootName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, config.CustomDomainID.String(), created.Annotations[customDomainIDAnnotationKey])
}

func TestIngressProvisioner_Apply_FailedOwnerCheckSkipsPrimaryWrite(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "owner-check-primary.example.com"
	predecessorID := uuid.New()

	first, err := p.Apply(ctx, RouteConfig{CustomDomainID: predecessorID, Domain: domain})
	require.NoError(t, err)

	// A claim that lost ownership does not adopt the predecessor's primary.
	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: uuid.New(),
		PredecessorIDs: []uuid.UUID{predecessorID},
		Domain:         domain,
		VerifyOwner:    func(context.Context) error { return ErrClaimNotLiveOwner },
	})
	require.ErrorIs(t, err, ErrClaimNotLiveOwner)

	primary, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, first.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, predecessorID.String(), primary.Annotations[customDomainIDAnnotationKey])
}
