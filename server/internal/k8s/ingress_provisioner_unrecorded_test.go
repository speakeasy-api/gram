package k8s

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8stesting "k8s.io/client-go/testing"
)

func requireIngressesPresent(t *testing.T, p CustomDomainProvisioner, names ...string) {
	t.Helper()
	for _, name := range names {
		require.NoError(t, p.Get(t.Context(), name), "ingress %s should still exist", name)
	}
}

func derivedIngressNames(t *testing.T, domain string) (string, string, string) {
	t.Helper()
	primary, err := SanitizeDomainForK8sName(domain)
	require.NoError(t, err)
	root, err := RootIngressName(primary)
	require.NoError(t, err)
	wellKnownRoot, err := WellKnownRootIngressName(primary)
	require.NoError(t, err)
	return primary, root, wellKnownRoot
}

func TestIngressProvisioner_DeleteUnrecordedBinding_RemovesIngressesCarryingOwnerID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "unrecorded-own.example.com"
	ownerID := uuid.New()
	rootTarget := "/mcp/default"

	_, err := p.Apply(ctx, RouteConfig{CustomDomainID: ownerID, Domain: domain, RootTarget: &rootTarget})
	require.NoError(t, err)

	require.NoError(t, p.DeleteUnrecordedBinding(ctx, ResourceOwner{CustomDomainID: ownerID, Domain: domain}))

	primary, root, wellKnownRoot := derivedIngressNames(t, domain)
	for _, name := range []string{primary, root, wellKnownRoot} {
		_, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, name, metav1.GetOptions{})
		require.True(t, k8serrors.IsNotFound(err), "ingress %s should be removed", name)
	}
}

func TestIngressProvisioner_DeleteUnrecordedBinding_KeepsIngressesOfOtherClaims(t *testing.T) {
	t.Parallel()
	rootTarget := "/mcp/default"

	tests := []struct {
		name    string
		ownerID uuid.UUID
	}{
		{name: "annotated with another claim ID", ownerID: uuid.New()},
		{name: "without a custom domain ID annotation", ownerID: uuid.Nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p, _ := newIngressProvisioner(t)
			domain := "unrecorded-other.example.com"

			_, err := p.Apply(ctx, RouteConfig{CustomDomainID: tt.ownerID, Domain: domain, RootTarget: &rootTarget})
			require.NoError(t, err)

			require.NoError(t, p.DeleteUnrecordedBinding(ctx, ResourceOwner{CustomDomainID: uuid.New(), Domain: domain}))

			primary, root, wellKnownRoot := derivedIngressNames(t, domain)
			requireIngressesPresent(t, p, primary, root, wellKnownRoot)
		})
	}
}

func TestIngressProvisioner_DeleteUnrecordedBinding_KeepsOwnerIDOnAnotherHostname(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "unrecorded-host.example.com"
	ownerID := uuid.New()

	result, err := p.Apply(ctx, RouteConfig{CustomDomainID: ownerID, Domain: domain})
	require.NoError(t, err)

	// The object at the derived name carries the ID but serves another host.
	ingress, err := cs.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, result.ResourceName, metav1.GetOptions{})
	require.NoError(t, err)
	ingress.Spec.Rules[0].Host = "elsewhere.example.com"
	_, err = cs.NetworkingV1().Ingresses(ingressTestNamespace).Update(ctx, ingress, metav1.UpdateOptions{})
	require.NoError(t, err)

	require.NoError(t, p.DeleteUnrecordedBinding(ctx, ResourceOwner{CustomDomainID: ownerID, Domain: domain}))
	requireIngressesPresent(t, p, result.ResourceName)
}

func TestIngressProvisioner_DeleteUnrecordedBinding_NilOwnerIsNoop(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _ := newIngressProvisioner(t)
	domain := "unrecorded-nil.example.com"

	result, err := p.Apply(ctx, RouteConfig{Domain: domain})
	require.NoError(t, err)

	require.NoError(t, p.DeleteUnrecordedBinding(ctx, ResourceOwner{CustomDomainID: uuid.Nil, Domain: domain}))
	requireIngressesPresent(t, p, result.ResourceName)
}

func TestIngressProvisioner_UpsertAuxiliaryIngress_MissingPrimaryIsRetryable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, _ := newIngressProvisioner(t)
	ip, ok := p.(*IngressProvisioner)
	require.True(t, ok)
	domain := "missing-primary.example.com"
	ownerID := uuid.New()

	primary, root, _ := derivedIngressNames(t, domain)
	secretName, err := TLSSecretName(primary)
	require.NoError(t, err)
	rootIngress := ip.buildRootIngress(root, domain, ownerID, secretName, nil, "/mcp/default")

	err = ip.upsertAuxiliaryIngress(ctx, primary, rootIngress, ResourceOwner{CustomDomainID: ownerID, Domain: domain}, false, RouteConfig{
		CustomDomainID: ownerID,
		Domain:         domain,
	})
	require.ErrorIs(t, err, ErrPrimaryIngressMissing)
	require.NotErrorIs(t, err, ErrResourceOwnershipConflict)

	_, err = ip.clientset.NetworkingV1().Ingresses(ingressTestNamespace).Get(ctx, root, metav1.GetOptions{})
	require.True(t, k8serrors.IsNotFound(err), "root ingress must not be written without a primary")
}

func TestIngressProvisioner_Apply_ChecksLiveOwnerBetweenReadAndWriteOfEachIngress(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, cs := newIngressProvisioner(t)
	domain := "owner-check-order.example.com"
	ownerID := uuid.New()
	rootTarget := "/mcp/default"

	// The first Apply creates every ingress; the second updates them.
	for range 2 {
		cs.ClearActions()
		// Each entry is the number of client actions recorded when the live
		// owner check ran.
		var checks []int
		_, err := p.Apply(ctx, RouteConfig{
			CustomDomainID: ownerID,
			Domain:         domain,
			RootTarget:     &rootTarget,
			VerifyOwner: func(context.Context) error {
				checks = append(checks, len(cs.Actions()))
				return nil
			},
		})
		require.NoError(t, err)

		actions := cs.Actions()
		writes := 0
		for i, action := range actions {
			if action.GetResource().Resource != "ingresses" || (action.GetVerb() != "create" && action.GetVerb() != "update") {
				continue
			}
			writes++
			name := ingressActionName(t, action)
			lastRead := -1
			for j := i - 1; j >= 0; j-- {
				if get, ok := actions[j].(k8stesting.GetAction); ok && actions[j].GetVerb() == "get" && get.GetName() == name {
					lastRead = j
					break
				}
			}
			require.GreaterOrEqual(t, lastRead, 0, "%s of %s must follow a read", action.GetVerb(), name)
			checkedAfterRead := false
			for _, at := range checks {
				if at > lastRead && at <= i {
					checkedAfterRead = true
				}
			}
			require.True(t, checkedAfterRead, "the live owner check must run between the read and the %s of %s", action.GetVerb(), name)
		}
		require.Equal(t, 3, writes)
	}
}

func ingressActionName(t *testing.T, action k8stesting.Action) string {
	t.Helper()
	// Create and update actions share this method set.
	write, ok := action.(k8stesting.CreateAction)
	require.True(t, ok, "unexpected action %T", action)
	ingress, ok := write.GetObject().(*networkingv1.Ingress)
	require.True(t, ok)
	return ingress.Name
}
