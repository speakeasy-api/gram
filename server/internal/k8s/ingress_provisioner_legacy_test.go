package k8s

import (
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"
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

const (
	legacyTestDomain        = "legacy.example.com"
	legacyTestPrimary       = "legacy-example-com"
	legacyTestRoot          = "legacy-example-com-root"
	legacyTestWellKnownRoot = "legacy-example-com-wellknown-root"
	legacyTestSecret        = "legacy-example-com-tls"
	legacyTestAllowlist     = "10.0.0.0/8"
)

type legacyFixture struct {
	primaryUID types.UID
}

// seedLegacyResources creates the unhashed-name primary, root and well-known
// root Ingresses, the TLS Secret, and the ingress-shim Certificate that a
// custom domain carried before resource names included a hostname digest.
func seedLegacyResources(t *testing.T, p CustomDomainProvisioner, cs *fake.Clientset, annotations map[string]string) legacyFixture {
	t.Helper()
	ctx := t.Context()
	fixture := legacyFixture{primaryUID: "legacy-primary-uid"}
	for _, item := range []struct {
		name string
		role string
		uid  types.UID
	}{
		{name: legacyTestPrimary, role: customDomainRoleMain, uid: fixture.primaryUID},
		{name: legacyTestRoot, role: customDomainRoleRoot, uid: "legacy-root-uid"},
		{name: legacyTestWellKnownRoot, role: customDomainRoleWellKnownRoot, uid: "legacy-wellknown-root-uid"},
	} {
		ingressAnnotations := map[string]string{allowlistAnnotationKey: legacyTestAllowlist}
		maps.Copy(ingressAnnotations, annotations)
		_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Create(ctx, &networkingv1.Ingress{
			ObjectMeta: metav1.ObjectMeta{
				Name:            item.name,
				Namespace:       ingressTestNamespace,
				UID:             item.uid,
				ResourceVersion: "1",
				Annotations:     ingressAnnotations,
				Labels: map[string]string{
					managedByLabelKey:    managedByLabelValue,
					customDomainLabelKey: legacyTestDomain,
					customDomainRoleKey:  item.role,
				},
			},
			Spec: networkingv1.IngressSpec{
				Rules: []networkingv1.IngressRule{{Host: legacyTestDomain}},
				TLS:   []networkingv1.IngressTLS{{Hosts: []string{legacyTestDomain}, SecretName: legacyTestSecret}},
			},
		}, metav1.CreateOptions{})
		require.NoError(t, err)
	}

	seedSecret(t, cs, legacyTestSecret, map[string][]byte{corev1.TLSCertKey: newCertificatePEM(t, legacyTestDomain, time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(24*time.Hour))})

	certificate := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{"name": legacyTestSecret, "namespace": ingressTestNamespace},
		"spec":     map[string]any{"secretName": legacyTestSecret, "dnsNames": []any{legacyTestDomain}},
	}}
	certificate.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: networkingv1.SchemeGroupVersion.String(), Kind: "Ingress", Name: legacyTestPrimary, UID: fixture.primaryUID}})
	provisioner, ok := p.(*IngressProvisioner)
	require.True(t, ok)
	provisioner.dynamicClient = newGuardedCertificateClient(t, certificate, newReadyHashedCertificate(t))
	return fixture
}

// newReadyHashedCertificate returns an issued Certificate for the hashed
// binding of legacyTestDomain, so Apply treats the hashed binding as serving.
func newReadyHashedCertificate(t *testing.T) *unstructured.Unstructured {
	t.Helper()
	hashedSecret, err := TLSSecretNameForDomain(legacyTestDomain)
	require.NoError(t, err)
	now := time.Now().UTC()
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "cert-manager.io/v1", "kind": "Certificate",
		"metadata": map[string]any{"name": hashedSecret, "namespace": ingressTestNamespace},
		"spec":     map[string]any{"secretName": hashedSecret, "dnsNames": []any{legacyTestDomain}},
		"status": map[string]any{
			"notBefore":  now.Add(-time.Hour).Format(time.RFC3339),
			"notAfter":   now.Add(24 * time.Hour).Format(time.RFC3339),
			"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
		},
	}}
}

// removeHashedCertificate leaves the hashed binding without an issued
// certificate, as during the cutover before cert-manager issues it.
func removeHashedCertificate(t *testing.T, p CustomDomainProvisioner) {
	t.Helper()
	hashedSecret, err := TLSSecretNameForDomain(legacyTestDomain)
	require.NoError(t, err)
	provisioner, ok := p.(*IngressProvisioner)
	require.True(t, ok)
	require.NoError(t, provisioner.dynamicClient.Resource(certificateGVR).Namespace(ingressTestNamespace).Delete(t.Context(), hashedSecret, metav1.DeleteOptions{}))
}

func requireIngressGone(t *testing.T, cs *fake.Clientset, name string) {
	t.Helper()
	_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(t.Context(), name, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err), "ingress %s should be deleted, got %v", name, err)
}

// requireLegacySecretKept asserts that legacy cleanup leaves the TLS Secret in
// place; only Ingresses route traffic.
func requireLegacySecretKept(t *testing.T, cs *fake.Clientset) {
	t.Helper()
	requireSecretKept(t, cs, legacyTestSecret)
}

func requireIngressAllowlist(t *testing.T, cs *fake.Clientset, name, allowlist string) {
	t.Helper()
	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(t.Context(), name, metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, allowlist, ingress.Annotations[allowlistAnnotationKey])
}

func TestIngressProvisioner_Apply_RemovesLegacyResourcesForUnboundDomain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		annotated bool
	}{
		{name: "unannotated_exact_host", annotated: false},
		{name: "annotated_with_row_id", annotated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			id := uuid.New()
			var annotations map[string]string
			if tc.annotated {
				annotations = map[string]string{customDomainIDAnnotationKey: id.String()}
			}
			seedLegacyResources(t, p, cs, annotations)

			rootTarget := "/mcp/current"
			config := RouteConfig{
				CustomDomainID: id,
				Domain:         legacyTestDomain,
				ResourceName:   "",
				SecretName:     "",
				IPAllowlist:    []string{"192.0.2.10/32"},
				RootTarget:     &rootTarget,
			}
			result, err := p.Apply(ctx, config)
			require.NoError(t, err)
			require.NotEqual(t, legacyTestPrimary, result.ResourceName)
			require.NotEqual(t, legacyTestSecret, result.SecretName)

			requireIngressAllowlist(t, cs, result.ResourceName, "192.0.2.10/32")
			rootName, err := RootIngressName(result.ResourceName)
			require.NoError(t, err)
			requireIngressAllowlist(t, cs, rootName, "192.0.2.10/32")

			for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
				requireIngressGone(t, cs, name)
			}
			requireLegacySecretKept(t, cs)

			// A retry after the cleanup is a no-op.
			_, err = p.Apply(ctx, config)
			require.NoError(t, err)
			ingresses, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).List(ctx, metav1.ListOptions{})
			require.NoError(t, err)
			require.Len(t, ingresses.Items, 3)
		})
	}
}

func TestIngressProvisioner_Apply_KeepsLegacyResourcesOwnedByAnotherDomain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		annotations map[string]string
		hostless    bool
	}{
		{name: "annotated_for_another_domain", annotations: map[string]string{customDomainIDAnnotationKey: uuid.NewString()}},
		{name: "unannotated_without_host_rule", hostless: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			seedLegacyResources(t, p, cs, tc.annotations)
			if tc.hostless {
				for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
					ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
					require.NoError(t, err)
					ingress.Spec.Rules = []networkingv1.IngressRule{{Host: ""}}
					_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, ingress, metav1.UpdateOptions{})
					require.NoError(t, err)
				}
			}

			result, err := p.Apply(ctx, RouteConfig{
				CustomDomainID: uuid.New(),
				Domain:         legacyTestDomain,
				IPAllowlist:    []string{"192.0.2.10/32"},
			})
			require.NoError(t, err)
			requireIngressAllowlist(t, cs, result.ResourceName, "192.0.2.10/32")

			for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
				requireIngressAllowlist(t, cs, name, legacyTestAllowlist)
			}
			requireLegacySecretKept(t, cs)
		})
	}
}

func TestIngressProvisioner_Apply_FailedHashedApplyKeepsLegacyResources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)
	hashedName, err := SanitizeDomainForK8sName(legacyTestDomain)
	require.NoError(t, err)
	cs.PrependReactor("create", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
		create, ok := action.(k8stesting.CreateAction)
		if !ok {
			return false, nil, nil
		}
		ingress, ok := create.GetObject().(*networkingv1.Ingress)
		if ok && ingress.Name == hashedName {
			return true, nil, errors.New("create rejected")
		}
		return false, nil, nil
	})

	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: uuid.New(),
		Domain:         legacyTestDomain,
		IPAllowlist:    []string{"192.0.2.10/32"},
	})
	require.Error(t, err)

	for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
		requireIngressAllowlist(t, cs, name, legacyTestAllowlist)
	}
	requireLegacySecretKept(t, cs)
}

func TestIngressProvisioner_Apply_LegacyCleanupFailureFailsApplyAndRetries(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)
	failedOnce := false
	cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
		del, ok := action.(k8stesting.DeleteAction)
		if ok && del.GetName() == legacyTestPrimary && !failedOnce {
			failedOnce = true
			return true, nil, errors.New("transient deletion error")
		}
		return false, nil, nil
	})
	config := RouteConfig{CustomDomainID: uuid.New(), Domain: legacyTestDomain, IPAllowlist: []string{"192.0.2.10/32"}}
	_, err := p.Apply(ctx, config)
	require.Error(t, err)

	_, err = p.Apply(ctx, config)
	require.NoError(t, err)
	requireIngressGone(t, cs, legacyTestPrimary)
	requireLegacySecretKept(t, cs)
}

func TestIngressProvisioner_Apply_StoredHashedBindingRemovesLegacyResources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	id := uuid.New()
	hashedName, err := SanitizeDomainForK8sName(legacyTestDomain)
	require.NoError(t, err)
	hashedSecret, err := TLSSecretName(hashedName)
	require.NoError(t, err)

	// The hashed binding was applied and stored before legacy cleanup existed.
	_, err = p.Apply(ctx, RouteConfig{CustomDomainID: id, Domain: legacyTestDomain})
	require.NoError(t, err)
	seedLegacyResources(t, p, cs, nil)

	_, err = p.Apply(ctx, RouteConfig{
		CustomDomainID: id,
		Domain:         legacyTestDomain,
		ResourceName:   hashedName,
		SecretName:     hashedSecret,
		IPAllowlist:    []string{"192.0.2.10/32"},
	})
	require.NoError(t, err)

	requireIngressAllowlist(t, cs, hashedName, "192.0.2.10/32")
	for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
		requireIngressGone(t, cs, name)
	}
	requireLegacySecretKept(t, cs)
}

func TestIngressProvisioner_Apply_StoredLegacyBindingKeepsLegacyResources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)

	result, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: uuid.New(),
		Domain:         legacyTestDomain,
		ResourceName:   legacyTestPrimary,
		SecretName:     legacyTestSecret,
		IPAllowlist:    []string{"192.0.2.10/32"},
	})
	require.NoError(t, err)
	require.Equal(t, legacyTestPrimary, result.ResourceName)

	requireIngressAllowlist(t, cs, legacyTestPrimary, "192.0.2.10/32")
	requireLegacySecretKept(t, cs)
}

func TestIngressProvisioner_Delete_TerminatingLegacyIngressKeepsCleanupPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)
	hashedName, err := SanitizeDomainForK8sName(legacyTestDomain)
	require.NoError(t, err)
	hashedSecret, err := TLSSecretName(hashedName)
	require.NoError(t, err)

	// A finalizer holds the legacy primary: the delete is accepted, but the
	// object stays with a deletion timestamp and a new resource version.
	held := true
	cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
		del, ok := action.(k8stesting.DeleteAction)
		if !ok || del.GetName() != legacyTestPrimary || !held {
			return false, nil, nil
		}
		// Reactors run under the fake clientset's lock, so read the tracker.
		object, err := cs.Tracker().Get(networkingv1.SchemeGroupVersion.WithResource("ingresses"), ingressTestNamespace, legacyTestPrimary)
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
		terminating.ResourceVersion = "2"
		if err := cs.Tracker().Update(networkingv1.SchemeGroupVersion.WithResource("ingresses"), terminating, ingressTestNamespace); err != nil {
			return true, nil, fmt.Errorf("hold ingress: %w", err)
		}
		return true, nil, nil
	})

	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: legacyTestDomain}
	_, err = p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: legacyTestDomain})
	require.ErrorContains(t, err, "cleanup is pending")
	require.ErrorContains(t, p.Delete(ctx, hashedName, hashedSecret, owner), "cleanup is pending")
	// The hashed binding is removed even while legacy cleanup is pending.
	requireIngressGone(t, cs, hashedName)
	requireLegacySecretKept(t, cs)

	// The finalizer completes and the Ingress disappears; the retry succeeds.
	held = false
	require.NoError(t, cs.Tracker().Delete(networkingv1.SchemeGroupVersion.WithResource("ingresses"), ingressTestNamespace, legacyTestPrimary))
	require.NoError(t, p.Delete(ctx, hashedName, hashedSecret, owner))
	requireLegacySecretKept(t, cs)
}

func TestIngressProvisioner_Delete_DerivedBindingRemovesLegacyResources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)
	hashedName, err := SanitizeDomainForK8sName(legacyTestDomain)
	require.NoError(t, err)
	hashedSecret, err := TLSSecretName(hashedName)
	require.NoError(t, err)

	// A tombstone for a row that never stored names carries the derived
	// (hashed) identity checkpointed at deletion.
	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: legacyTestDomain}
	require.NoError(t, p.Delete(ctx, hashedName, hashedSecret, owner))

	for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
		requireIngressGone(t, cs, name)
	}
	requireLegacySecretKept(t, cs)

	// Retrying the delete is a no-op.
	require.NoError(t, p.Delete(ctx, hashedName, hashedSecret, owner))
}

func TestIngressProvisioner_Delete_DerivedBindingKeepsLegacyResourcesOwnedByAnotherDomain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, map[string]string{customDomainIDAnnotationKey: uuid.NewString()})
	hashedName, err := SanitizeDomainForK8sName(legacyTestDomain)
	require.NoError(t, err)
	hashedSecret, err := TLSSecretName(hashedName)
	require.NoError(t, err)

	require.NoError(t, p.Delete(ctx, hashedName, hashedSecret, ResourceOwner{CustomDomainID: uuid.New(), Domain: legacyTestDomain}))

	for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
		requireIngressAllowlist(t, cs, name, legacyTestAllowlist)
	}
	requireLegacySecretKept(t, cs)
}

func TestIngressProvisioner_Delete_HeldLegacyAuxiliaryDoesNotBlockOtherLegacyIngresses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, nil)
	hashedName, err := SanitizeDomainForK8sName(legacyTestDomain)
	require.NoError(t, err)
	hashedSecret, err := TLSSecretName(hashedName)
	require.NoError(t, err)

	// A finalizer holds the legacy root Ingress: the delete is accepted, but
	// the object stays with a deletion timestamp and a new resource version.
	cs.PrependReactor("delete", "ingresses", func(action k8stesting.Action) (bool, runtime.Object, error) {
		del, ok := action.(k8stesting.DeleteAction)
		if !ok || del.GetName() != legacyTestRoot {
			return false, nil, nil
		}
		// Reactors run under the fake clientset's lock, so read the tracker.
		object, err := cs.Tracker().Get(networkingv1.SchemeGroupVersion.WithResource("ingresses"), ingressTestNamespace, legacyTestRoot)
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
		terminating.ResourceVersion = "2"
		if err := cs.Tracker().Update(networkingv1.SchemeGroupVersion.WithResource("ingresses"), terminating, ingressTestNamespace); err != nil {
			return true, nil, fmt.Errorf("hold ingress: %w", err)
		}
		return true, nil, nil
	})

	owner := ResourceOwner{CustomDomainID: uuid.New(), Domain: legacyTestDomain}
	_, err = p.Apply(ctx, RouteConfig{CustomDomainID: owner.CustomDomainID, Domain: legacyTestDomain})
	require.ErrorContains(t, err, "cleanup is pending")
	requireIngressGone(t, cs, legacyTestPrimary)
	requireIngressGone(t, cs, legacyTestWellKnownRoot)

	require.ErrorContains(t, p.Delete(ctx, hashedName, hashedSecret, owner), "cleanup is pending")
	requireIngressGone(t, cs, hashedName)
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, legacyTestRoot, metav1.GetOptions{})
	require.NoError(t, err)
}
