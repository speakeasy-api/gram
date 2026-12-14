package k8s

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func findLegacyOwners(t *testing.T, p CustomDomainProvisioner, bindings ...LegacyBindingCandidate) []uuid.UUID {
	t.Helper()
	finder, ok := p.(LegacyResourceFinder)
	require.True(t, ok)
	owners, err := finder.FindLegacyResourceOwners(t.Context(), bindings)
	require.NoError(t, err)
	return owners
}

func TestIngressProvisioner_FindLegacyResourceOwners(t *testing.T) {
	t.Parallel()
	hashedName, err := SanitizeDomainForK8sName(legacyTestDomain)
	require.NoError(t, err)

	for _, tc := range []struct {
		name         string
		annotateID   string
		resourceName string
		otherDomain  bool
		found        bool
	}{
		{name: "unbound_row_unannotated_exact_host", found: true},
		{name: "stored_hashed_binding", resourceName: hashedName, found: true},
		{name: "annotated_with_row_id", annotateID: "self", found: true},
		{name: "stored_legacy_binding", resourceName: legacyTestPrimary, found: false},
		{name: "annotated_for_another_row", annotateID: uuid.NewString(), found: false},
		{name: "annotated_for_tombstoned_predecessor", annotateID: "predecessor", found: true},
		{name: "row_for_another_hostname", otherDomain: true, found: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, cs := newIngressProvisioner(t)
			id := uuid.New()
			predecessorID := uuid.New()
			var annotations map[string]string
			switch tc.annotateID {
			case "":
			case "self":
				annotations = map[string]string{customDomainIDAnnotationKey: id.String()}
			case "predecessor":
				annotations = map[string]string{customDomainIDAnnotationKey: predecessorID.String()}
			default:
				annotations = map[string]string{customDomainIDAnnotationKey: tc.annotateID}
			}
			seedLegacyResources(t, p, cs, annotations)

			domain := legacyTestDomain
			if tc.otherDomain {
				domain = "other.example.com"
			}
			owners := findLegacyOwners(t, p, LegacyBindingCandidate{CustomDomainID: id, Domain: domain, ResourceName: tc.resourceName, PredecessorIDs: []uuid.UUID{predecessorID}})
			if tc.found {
				require.Equal(t, []uuid.UUID{id}, owners)
			} else {
				require.Empty(t, owners)
			}
		})
	}
}

func TestIngressProvisioner_FindLegacyResourceOwners_SkipsTerminatingAndAbsent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	id := uuid.New()
	candidate := LegacyBindingCandidate{CustomDomainID: id, Domain: legacyTestDomain, ResourceName: ""}

	require.Empty(t, findLegacyOwners(t, p, candidate), "no legacy ingresses exist yet")

	seedLegacyResources(t, p, cs, nil)
	now := metav1.NewTime(time.Now())
	for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
		ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
		require.NoError(t, err)
		ingress.DeletionTimestamp = &now
		ingress.Finalizers = []string{"example.com/hold"}
		_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, ingress, metav1.UpdateOptions{})
		require.NoError(t, err)
	}
	require.Empty(t, findLegacyOwners(t, p, candidate), "terminating legacy ingresses are already being removed")
}

// The sweep finds a verified domain that was never reconciled after the
// cutover, and the reconcile it schedules replaces the legacy Ingresses, and
// the IP allowlist they carry, with the hashed binding.
func TestIngressProvisioner_FindLegacyResourceOwners_ApplyClearsLegacyIngresses(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	id := uuid.New()
	seedLegacyResources(t, p, cs, nil)
	candidate := LegacyBindingCandidate{CustomDomainID: id, Domain: legacyTestDomain, ResourceName: ""}

	require.Equal(t, []uuid.UUID{id}, findLegacyOwners(t, p, candidate))

	rootTarget := "/mcp/current"
	result, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: id,
		Domain:         legacyTestDomain,
		IPAllowlist:    []string{"192.0.2.10/32"},
		RootTarget:     &rootTarget,
	})
	require.NoError(t, err)

	for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
		requireIngressGone(t, cs, name)
	}
	requireIngressAllowlist(t, cs, result.ResourceName, "192.0.2.10/32")
	rootName, err := RootIngressName(result.ResourceName)
	require.NoError(t, err)
	requireIngressAllowlist(t, cs, rootName, "192.0.2.10/32")
	wellKnownRootName, err := WellKnownRootIngressName(result.ResourceName)
	require.NoError(t, err)
	requireIngressAllowlist(t, cs, wellKnownRootName, "192.0.2.10/32")
	// The TLS Secret is left to garbage collection through its Certificate.
	requireLegacySecretKept(t, cs)

	candidate.ResourceName = result.ResourceName
	require.Empty(t, findLegacyOwners(t, p, candidate), "a later sweep finds nothing to reconcile")
}

func TestIngressProvisioner_Apply_KeepsLegacyPrimaryUntilHashedCertificateIsIssued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		allowlist     []string
		wantAllowlist string
		pending       func(t *testing.T, p CustomDomainProvisioner)
	}{
		{
			name:          "certificate_missing",
			allowlist:     []string{"192.0.2.10/32"},
			wantAllowlist: "192.0.2.10/32",
			pending:       removeHashedCertificate,
		},
		{
			name:          "certificate_not_ready",
			allowlist:     []string{"192.0.2.10/32", "198.51.100.0/24"},
			wantAllowlist: "192.0.2.10/32,198.51.100.0/24",
			pending: func(t *testing.T, p CustomDomainProvisioner) {
				t.Helper()
				setHashedCertificateStatus(t, p, map[string]any{
					"conditions": []any{map[string]any{"type": "Ready", "status": "False"}},
				})
			},
		},
		{
			name:          "certificate_expired_allowlist_cleared",
			allowlist:     nil,
			wantAllowlist: "",
			pending: func(t *testing.T, p CustomDomainProvisioner) {
				t.Helper()
				now := time.Now().UTC()
				setHashedCertificateStatus(t, p, map[string]any{
					"notBefore":  now.Add(-48 * time.Hour).Format(time.RFC3339),
					"notAfter":   now.Add(-time.Hour).Format(time.RFC3339),
					"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
				})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			id := uuid.New()
			seedLegacyResources(t, p, cs, nil)
			tc.pending(t, p)

			rootTarget := "/mcp/current"
			config := RouteConfig{
				CustomDomainID: id,
				Domain:         legacyTestDomain,
				IPAllowlist:    tc.allowlist,
				RootTarget:     &rootTarget,
			}
			result, err := p.Apply(ctx, config)
			require.NoError(t, err)
			requireIngressAllowlist(t, cs, result.ResourceName, tc.wantAllowlist)

			// The legacy primary keeps serving its certificate, restricted like
			// the hashed binding; the legacy auxiliary routes are gone.
			requireIngressAllowlist(t, cs, legacyTestPrimary, tc.wantAllowlist)
			requireIngressGone(t, cs, legacyTestRoot)
			requireIngressGone(t, cs, legacyTestWellKnownRoot)
			candidate := LegacyBindingCandidate{CustomDomainID: id, Domain: legacyTestDomain, ResourceName: result.ResourceName}
			require.Equal(t, []uuid.UUID{id}, findLegacyOwners(t, p, candidate), "the sweep reconciles the domain again")

			// Once the hashed certificate is issued, the next Apply removes the
			// legacy primary.
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			hashed := newReadyHashedCertificate(t)
			_ = provisioner.dynamicClient.Resource(certificateGVR).Namespace(ingressTestNamespace).Delete(ctx, hashed.GetName(), metav1.DeleteOptions{})
			_, err = provisioner.dynamicClient.Resource(certificateGVR).Namespace(ingressTestNamespace).Create(ctx, hashed, metav1.CreateOptions{})
			require.NoError(t, err)

			config.ResourceName = result.ResourceName
			config.SecretName = result.SecretName
			_, err = p.Apply(ctx, config)
			require.NoError(t, err)
			requireIngressGone(t, cs, legacyTestPrimary)
			require.Empty(t, findLegacyOwners(t, p, candidate))
		})
	}
}

func TestIngressProvisioner_Apply_PendingCertificateKeepsLegacyPrimaryOfAnotherDomain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	seedLegacyResources(t, p, cs, map[string]string{customDomainIDAnnotationKey: uuid.NewString()})
	removeHashedCertificate(t, p)

	_, err := p.Apply(ctx, RouteConfig{
		CustomDomainID: uuid.New(),
		Domain:         legacyTestDomain,
		IPAllowlist:    []string{"192.0.2.10/32"},
	})
	require.NoError(t, err)
	for _, name := range []string{legacyTestPrimary, legacyTestRoot, legacyTestWellKnownRoot} {
		requireIngressAllowlist(t, cs, name, legacyTestAllowlist)
	}
}

func setHashedCertificateStatus(t *testing.T, p CustomDomainProvisioner, status map[string]any) {
	t.Helper()
	provisioner, ok := p.(*IngressProvisioner)
	require.True(t, ok)
	certificates := provisioner.dynamicClient.Resource(certificateGVR).Namespace(ingressTestNamespace)
	hashed := newReadyHashedCertificate(t)
	current, err := certificates.Get(t.Context(), hashed.GetName(), metav1.GetOptions{})
	require.NoError(t, err)
	current.Object["status"] = status
	_, err = certificates.Update(t.Context(), current, metav1.UpdateOptions{})
	require.NoError(t, err)
}

func TestIngressProvisioner_Apply_KeepsLegacyPrimaryWhenHashedCertificateWouldBeRemovedWithIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(certificate map[string]any)
	}{
		{
			name: "owned_by_legacy_primary",
			mutate: func(certificate map[string]any) {
				metadata, ok := certificate["metadata"].(map[string]any)
				if !ok {
					panic("certificate metadata is not an object")
				}
				metadata["ownerReferences"] = []any{map[string]any{
					"apiVersion": "networking.k8s.io/v1", "kind": "Ingress", "name": legacyTestPrimary, "uid": "legacy-primary-uid",
				}}
			},
		},
		{
			name: "terminating",
			mutate: func(certificate map[string]any) {
				metadata, ok := certificate["metadata"].(map[string]any)
				if !ok {
					panic("certificate metadata is not an object")
				}
				metadata["deletionTimestamp"] = time.Now().UTC().Format(time.RFC3339)
				metadata["finalizers"] = []any{"example.com/hold"}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, cs := newIngressProvisioner(t)
			seedLegacyResources(t, p, cs, nil)
			provisioner, ok := p.(*IngressProvisioner)
			require.True(t, ok)
			certificates := provisioner.dynamicClient.Resource(certificateGVR).Namespace(ingressTestNamespace)
			hashed := newReadyHashedCertificate(t)
			current, err := certificates.Get(ctx, hashed.GetName(), metav1.GetOptions{})
			require.NoError(t, err)
			tc.mutate(current.Object)
			_, err = certificates.Update(ctx, current, metav1.UpdateOptions{})
			require.NoError(t, err)

			_, err = p.Apply(ctx, RouteConfig{
				CustomDomainID: uuid.New(),
				Domain:         legacyTestDomain,
				IPAllowlist:    []string{"192.0.2.10/32"},
			})
			require.NoError(t, err)
			requireIngressAllowlist(t, cs, legacyTestPrimary, "192.0.2.10/32")
		})
	}
}
