package base

import (
	"context"
	"testing"

	k8serr "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	instancetypeapi "kubevirt.io/api/instancetype"
	instancetype "kubevirt.io/api/instancetype/v1beta1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func instancetypeScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := instancetype.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func TestLookupInstancetype(t *testing.T) {
	scheme := instancetypeScheme(t)
	namespaced := &instancetype.VirtualMachineInstancetype{
		ObjectMeta: metav1.ObjectMeta{Name: "u1.medium", Namespace: "target"},
	}
	cluster := &instancetype.VirtualMachineClusterInstancetype{
		ObjectMeta: metav1.ObjectMeta{Name: "u1.large"},
	}
	both := &instancetype.VirtualMachineClusterInstancetype{
		ObjectMeta: metav1.ObjectMeta{Name: "u1.medium"},
	}

	tests := []struct {
		name     string
		objects  []client.Object
		lookup   string
		wantKind string
		wantMiss bool
	}{
		{
			name:     "namespaced wins over cluster",
			objects:  []client.Object{namespaced, both},
			lookup:   "u1.medium",
			wantKind: instancetypeapi.SingularResourceName,
		},
		{
			name:     "cluster fallback",
			objects:  []client.Object{cluster},
			lookup:   "u1.large",
			wantKind: instancetypeapi.ClusterSingularResourceName,
		},
		{
			name:     "missing",
			objects:  nil,
			lookup:   "missing",
			wantMiss: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.objects...).Build()
			kind, err := LookupInstancetype(c, "target", tt.lookup)
			if tt.wantMiss {
				if !k8serr.IsNotFound(err) {
					t.Fatalf("err = %v, want NotFound", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if kind != tt.wantKind {
				t.Fatalf("kind = %q, want %q", kind, tt.wantKind)
			}
		})
	}
}

func TestLookupPreference(t *testing.T) {
	scheme := instancetypeScheme(t)
	namespaced := &instancetype.VirtualMachinePreference{
		ObjectMeta: metav1.ObjectMeta{Name: "rhel.9", Namespace: "target"},
	}
	cluster := &instancetype.VirtualMachineClusterPreference{
		ObjectMeta: metav1.ObjectMeta{Name: "windows.11"},
	}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(namespaced, cluster).Build()

	kind, err := LookupPreference(c, "target", "rhel.9")
	if err != nil {
		t.Fatal(err)
	}
	if kind != instancetypeapi.SingularPreferenceResourceName {
		t.Fatalf("kind = %q, want namespaced", kind)
	}

	kind, err = LookupPreference(c, "target", "windows.11")
	if err != nil {
		t.Fatal(err)
	}
	if kind != instancetypeapi.ClusterSingularPreferenceResourceName {
		t.Fatalf("kind = %q, want cluster", kind)
	}

	_, err = LookupPreference(c, "target", "missing")
	if !k8serr.IsNotFound(err) {
		t.Fatalf("err = %v, want NotFound", err)
	}
}

// namespacedErrClient fails the first Get and would succeed on a later one.
type namespacedErrClient struct {
	client.Client
	gets int
	err  error
}

func (c *namespacedErrClient) Get(_ context.Context, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
	c.gets++
	if c.gets == 1 {
		return c.err
	}
	return nil
}

func TestLookupStopsOnNamespacedError(t *testing.T) {
	denied := k8serr.NewServiceUnavailable("destination unavailable")
	for _, lookup := range []func(client.Client) error{
		func(c client.Client) error {
			_, err := LookupInstancetype(c, "target", "u1.medium")
			return err
		},
		func(c client.Client) error {
			_, err := LookupPreference(c, "target", "rhel.9")
			return err
		},
	} {
		c := &namespacedErrClient{err: denied}
		err := lookup(c)
		if c.gets != 1 {
			t.Fatalf("gets = %d, want 1", c.gets)
		}
		if err == nil || k8serr.IsNotFound(err) {
			t.Fatalf("err = %v, want the namespaced lookup error", err)
		}
	}
}
