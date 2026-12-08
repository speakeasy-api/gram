package k8s

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	k8serrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/watch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

var secretsGVR = corev1.SchemeGroupVersion.WithResource("secrets")

// secretReactorTarget is implemented by the typed and dynamic fake clients.
type secretReactorTarget interface {
	PrependReactor(verb, resource string, reaction k8stesting.ReactionFunc)
	PrependWatchReactor(resource string, reaction k8stesting.WatchReactionFunc)
}

// guardSecretAPI fails the test on any Secret API call made through client.
// The package never calls the Secret API; test fixtures seed and inspect
// Secrets through the object tracker, which bypasses reactors.
func guardSecretAPI(tb testing.TB, client secretReactorTarget) {
	tb.Helper()
	client.PrependReactor("*", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		tb.Errorf("unexpected Secret API call: %s %s", action.GetVerb(), action.GetResource().Resource)
		return true, nil, k8serrors.NewForbidden(corev1.Resource("secrets"), "", fmt.Errorf("secret %s is not allowed", action.GetVerb()))
	})
	client.PrependWatchReactor("secrets", func(action k8stesting.Action) (bool, watch.Interface, error) {
		tb.Errorf("unexpected Secret API call: watch %s", action.GetResource().Resource)
		return true, nil, k8serrors.NewForbidden(corev1.Resource("secrets"), "", fmt.Errorf("secret watch is not allowed"))
	})
}

func newGuardedClientset(tb testing.TB, objects ...runtime.Object) *fake.Clientset {
	tb.Helper()
	cs := fake.NewSimpleClientset(objects...)
	guardSecretAPI(tb, cs)
	return cs
}

func newGuardedCertificateClient(tb testing.TB, objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	tb.Helper()
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{certificateGVR: "CertificateList"}, objects...)
	guardSecretAPI(tb, client)
	return client
}

// seedSecret stores a TLS Secret the way cert-manager would, without an API call.
func seedSecret(t *testing.T, cs *fake.Clientset, name string, data map[string][]byte) *corev1.Secret {
	t.Helper()
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ingressTestNamespace},
		Data:       data,
	}
	require.NoError(t, cs.Tracker().Add(secret))
	return secret
}

func requireSecretKept(t *testing.T, cs *fake.Clientset, name string) {
	t.Helper()
	_, err := cs.Tracker().Get(secretsGVR, ingressTestNamespace, name)
	require.NoError(t, err, "secret %s should still exist: Delete never deletes it and the fake client has no garbage collector", name)
}

// guardRecorder captures guard failures so the guard itself can be tested.
type guardRecorder struct {
	testing.TB
	failures []string
}

func (r *guardRecorder) Errorf(format string, args ...any) {
	r.failures = append(r.failures, fmt.Sprintf(format, args...))
}

func TestGuardSecretAPI_RefusesEverySecretCall(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	recorder := &guardRecorder{TB: t, failures: nil}
	cs := newGuardedClientset(recorder)
	seedSecret(t, cs, "seeded-tls", nil)

	_, getErr := cs.CoreV1().Secrets(ingressTestNamespace).Get(ctx, "seeded-tls", metav1.GetOptions{})
	_, listErr := cs.CoreV1().Secrets(ingressTestNamespace).List(ctx, metav1.ListOptions{})
	deleteErr := cs.CoreV1().Secrets(ingressTestNamespace).Delete(ctx, "seeded-tls", metav1.DeleteOptions{})
	_, watchErr := cs.CoreV1().Secrets(ingressTestNamespace).Watch(ctx, metav1.ListOptions{})
	for _, err := range []error{getErr, listErr, deleteErr, watchErr} {
		require.True(t, k8serrors.IsForbidden(err), "guard must refuse the call: %v", err)
	}

	dynamicRecorder := &guardRecorder{TB: t, failures: nil}
	dynamicClient := newGuardedCertificateClient(dynamicRecorder)
	_, err := dynamicClient.Resource(secretsGVR).Namespace(ingressTestNamespace).Get(ctx, "seeded-tls", metav1.GetOptions{})
	require.True(t, k8serrors.IsForbidden(err), "guard must refuse the dynamic call: %v", err)

	require.Len(t, recorder.failures, 4)
	require.Len(t, dynamicRecorder.failures, 1)
	requireSecretKept(t, cs, "seeded-tls")
}
