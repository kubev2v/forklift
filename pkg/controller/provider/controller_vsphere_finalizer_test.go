package provider

import (
	"context"
	"errors"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/controller/base"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	libcontainer "github.com/kubev2v/forklift/pkg/lib/inventory/container"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	ctrlutil "sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func vsphereFinalizerTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := api.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

// An upgraded 2.x vSphere provider (observedGeneration == generation, no
// finalizer) must not be orphaned by the first reconcile that adds the
// finalizer: the predicate ignores the metadata-only patch, so the reconcile
// must continue inline.
func TestReconcileUpgradedVSphereProviderAddsFinalizerAndRequeues(t *testing.T) {
	pt := api.VSphere
	provider := &api.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "provider",
			Namespace:  "ns",
			Generation: 1,
		},
		Spec: api.ProviderSpec{
			Type: &pt,
			// Empty URL keeps the test offline: the blocker skips the connection test.
			URL:    "",
			Secret: core.ObjectReference{Name: "provider-secret", Namespace: "ns"},
		},
	}
	provider.Status.Phase = Ready
	provider.Status.ObservedGeneration = 1
	provider.Status.SetCondition(
		libcnd.Condition{Type: ConnectionTestSucceeded, Status: True, Category: Required},
		libcnd.Condition{Type: InventoryCreated, Status: True, Category: Required},
		libcnd.Condition{Type: libcnd.Ready, Status: True, Category: Required},
	)

	secret := &core.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "provider-secret", Namespace: "ns"},
		Data: map[string][]byte{
			"user":               []byte("user"),
			"password":           []byte("pass"),
			"insecureSkipVerify": []byte("true"),
		},
	}

	cl := fake.NewClientBuilder().
		WithScheme(vsphereFinalizerTestScheme(t)).
		WithStatusSubresource(&api.Provider{}).
		WithObjects(provider, secret).
		Build()

	r := Reconciler{
		Reconciler: base.Reconciler{
			EventRecorder: events.NewFakeRecorder(32),
			Client:        cl,
			Log:           logging.WithName("vsphere-finalizer-test"),
		},
		catalog:   &Catalog{},
		container: libcontainer.New(),
	}

	result, err := r.Reconcile(
		context.Background(),
		reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "provider"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	stored := &api.Provider{}
	if err := cl.Get(context.Background(), client.ObjectKeyFromObject(provider), stored); err != nil {
		t.Fatalf("failed to get stored provider: %v", err)
	}

	if !ctrlutil.ContainsFinalizer(stored, api.VSphereProviderFinalizer) {
		t.Error("expected the vSphere finalizer to be added")
	}
	if result.RequeueAfter <= 0 {
		t.Errorf(
			"expected a requeue while the provider is not Ready, got %v",
			result.RequeueAfter)
	}
	// Proves the reconcile continued past the finalizer block into validation.
	if !stored.Status.HasCondition(UrlNotValid) {
		t.Error("expected the UrlNotValid blocker — validation must run during the same reconcile")
	}
	if stored.Status.IsReady() {
		t.Error("expected the provider not to be Ready after a validation blocker")
	}
	if stored.Status.Phase == Ready {
		t.Errorf(
			"expected a fresh validation-failure phase, got the stale 2.x phase %q",
			stored.Status.Phase)
	}
}

// A stale ConnectionAuthFailed must not swallow a finalizer patch error: the
// auth override is registered after the ensure, so the error forces a retry.
func TestReconcileVSphereFinalizerPatchErrorRetriesDespiteStaleAuthFailure(t *testing.T) {
	pt := api.VSphere
	provider := &api.Provider{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "provider",
			Namespace:  "ns",
			Generation: 1,
		},
		Spec: api.ProviderSpec{
			Type:   &pt,
			Secret: core.ObjectReference{Name: "provider-secret", Namespace: "ns"},
		},
	}
	provider.Status.ObservedGeneration = 1
	provider.Status.SetCondition(
		libcnd.Condition{Type: ConnectionAuthFailed, Status: True, Category: Critical},
	)

	cl := fake.NewClientBuilder().
		WithScheme(vsphereFinalizerTestScheme(t)).
		WithObjects(provider).
		WithInterceptorFuncs(interceptor.Funcs{
			Patch: func(
				ctx context.Context,
				c client.WithWatch,
				obj client.Object,
				patch client.Patch,
				opts ...client.PatchOption,
			) error {
				return errors.New("injected patch failure")
			},
		}).
		Build()

	r := Reconciler{
		Reconciler: base.Reconciler{
			EventRecorder: events.NewFakeRecorder(32),
			Client:        cl,
			Log:           logging.WithName("vsphere-finalizer-patch-error-test"),
		},
		catalog:   &Catalog{},
		container: libcontainer.New(),
	}

	result, err := r.Reconcile(
		context.Background(),
		reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "ns", Name: "provider"}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if result.RequeueAfter != base.SlowReQ {
		t.Errorf(
			"expected Ended() to force %v retry on the patch error, got %v",
			base.SlowReQ,
			result.RequeueAfter)
	}

	stored := &api.Provider{}
	if err := cl.Get(
		context.Background(),
		client.ObjectKeyFromObject(provider),
		stored); err != nil {
		t.Fatalf("failed to get stored provider: %v", err)
	}
	if ctrlutil.ContainsFinalizer(stored, api.VSphereProviderFinalizer) {
		t.Error("finalizer must not be present when the patch failed")
	}
	if !stored.Status.HasCondition(ConnectionAuthFailed) {
		t.Error("stale auth failure condition must remain untouched")
	}
}
