package host

import (
	"strings"
	"testing"

	api "github.com/kubev2v/forklift/pkg/apis/forklift/v1beta1"
	"github.com/kubev2v/forklift/pkg/controller/base"
	"github.com/kubev2v/forklift/pkg/controller/provider/web/vsphere"
	libcnd "github.com/kubev2v/forklift/pkg/lib/condition"
	"github.com/kubev2v/forklift/pkg/lib/logging"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestSetOverallStatusConditions(t *testing.T) {
	cases := []struct {
		name           string
		overallStatus  string
		wantNotGreen   bool
		wantNotHealthy bool
		wantBlocker    bool
	}{
		{
			name:          "green",
			overallStatus: "green",
		},
		{
			name:          "yellow",
			overallStatus: "yellow",
			wantNotGreen:  true,
		},
		{
			name:          "gray",
			overallStatus: "gray",
			wantNotGreen:  true,
		},
		{
			name:           "red",
			overallStatus:  "red",
			wantNotGreen:   true,
			wantNotHealthy: true,
			wantBlocker:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			host := &api.Host{}
			setOverallStatusConditions(host, tc.overallStatus)

			if got := host.Status.HasCondition(HostStatusNotGreen); got != tc.wantNotGreen {
				t.Errorf("HostStatusNotGreen = %v, want %v", got, tc.wantNotGreen)
			}
			if got := host.Status.HasCondition(NotHealthy); got != tc.wantNotHealthy {
				t.Errorf("NotHealthy = %v, want %v", got, tc.wantNotHealthy)
			}
			if got := host.Status.HasBlockerCondition(); got != tc.wantBlocker {
				t.Errorf("HasBlockerCondition = %v, want %v", got, tc.wantBlocker)
			}

			if tc.wantNotGreen {
				cnd := host.Status.FindCondition(HostStatusNotGreen)
				if cnd == nil {
					t.Fatal("expected HostStatusNotGreen condition")
				}
				if cnd.Category != Warn {
					t.Errorf("HostStatusNotGreen category = %q, want %q", cnd.Category, Warn)
				}
			}
			if tc.wantNotHealthy {
				cnd := host.Status.FindCondition(NotHealthy)
				if cnd == nil {
					t.Fatal("expected NotHealthy condition")
				}
				if cnd.Category != Critical {
					t.Errorf("NotHealthy category = %q, want %q", cnd.Category, Critical)
				}
			}
		})
	}
}

func testReconciler(cli client.Client) *Reconciler {
	r := &Reconciler{
		Reconciler: base.Reconciler{
			Client: cli,
			Log:    logging.WithName("test"),
		},
	}
	return r
}

func hostWithProvider(provider *api.Provider, secretRef core.ObjectReference, ipAddress string) *api.Host {
	host := &api.Host{
		ObjectMeta: metav1.ObjectMeta{Name: "test-host", Namespace: "test-namespace"},
		Spec: api.HostSpec{
			Provider:  core.ObjectReference{Name: provider.Name, Namespace: provider.Namespace},
			IpAddress: ipAddress,
			Secret:    secretRef,
		},
	}
	host.Provider.Source = provider
	return host
}

func vsphereType() *api.ProviderType {
	t := api.VSphere
	return &t
}

func sourceProvider(namespace string, sdk string) *api.Provider {
	settings := map[string]string{}
	if sdk != "" {
		settings[api.SDK] = sdk
	}
	return &api.Provider{
		ObjectMeta: metav1.ObjectMeta{Name: "test-provider", Namespace: namespace},
		Spec: api.ProviderSpec{
			Type:     vsphereType(),
			Settings: settings,
			Secret:   core.ObjectReference{Name: "provider-secret", Namespace: namespace},
		},
	}
}

func providerSecret2(t *testing.T, name, namespace string) *core.Secret {
	t.Helper()
	return testSecret(name, namespace, nil, map[string][]byte{
		"user":               []byte("esxi-user"),
		"password":           []byte("esxi-password"),
		"insecureSkipVerify": []byte("true"),
	})
}

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := core.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := api.SchemeBuilder.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func testSecret(name, namespace string, labels map[string]string, data map[string][]byte) *core.Secret {
	return &core.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: labels},
		Data:       data,
	}
}

func TestEffectiveSecretFallsBackToProviderCredentials(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("esxi-user"),
		"password":           []byte("esxi-password"),
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	effective, err := r.effectiveSecret(hostSecret, provider)
	if err != nil {
		t.Fatalf("effectiveSecret returned error: %v", err)
	}
	if string(effective.Data["user"]) != "esxi-user" {
		t.Errorf("user = %q, want %q", effective.Data["user"], "esxi-user")
	}
	if string(effective.Data["password"]) != "esxi-password" {
		t.Errorf("password = %q, want %q", effective.Data["password"], "esxi-password")
	}
	if string(effective.Data["insecureSkipVerify"]) != "true" {
		t.Errorf("insecureSkipVerify = %q, want %q", effective.Data["insecureSkipVerify"], "true")
	}
	// The secret itself must be left unchanged.
	if _, found := hostSecret.Data["user"]; found {
		t.Errorf("host secret must not be modified")
	}
	if _, found := hostSecret.Data["password"]; found {
		t.Errorf("host secret must not be modified")
	}
}

func TestEffectiveSecretKeepsHostValues(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.VCenter)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("vcenter-user"),
		"password":           []byte("vcenter-password"),
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("host-user"),
		"password":           []byte("host-password"),
		"insecureSkipVerify": []byte("false"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	effective, err := r.effectiveSecret(hostSecret, provider)
	if err != nil {
		t.Fatalf("effectiveSecret returned error: %v", err)
	}
	if string(effective.Data["user"]) != "host-user" {
		t.Errorf("user = %q, want %q", effective.Data["user"], "host-user")
	}
	if string(effective.Data["password"]) != "host-password" {
		t.Errorf("password = %q, want %q", effective.Data["password"], "host-password")
	}
	if string(effective.Data["insecureSkipVerify"]) != "false" {
		t.Errorf("insecureSkipVerify = %q, want %q", effective.Data["insecureSkipVerify"], "false")
	}
}

func TestEffectiveSecretFillsMissingPasswordOnly(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":     []byte("esxi-user"),
		"password": []byte("esxi-password"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("host-user"),
		"insecureSkipVerify": []byte("true"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	effective, err := r.effectiveSecret(hostSecret, provider)
	if err != nil {
		t.Fatalf("effectiveSecret returned error: %v", err)
	}
	if string(effective.Data["user"]) != "host-user" {
		t.Errorf("user = %q, want %q", effective.Data["user"], "host-user")
	}
	if string(effective.Data["password"]) != "esxi-password" {
		t.Errorf("password = %q, want %q", effective.Data["password"], "esxi-password")
	}
}

func TestEffectiveSecretSkipsNonVSphereProvider(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	ovirt := api.OVirt
	provider.Spec.Type = &ovirt
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":     []byte("ovirt-user"),
		"password": []byte("ovirt-password"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	effective, err := r.effectiveSecret(hostSecret, provider)
	if err != nil {
		t.Fatalf("effectiveSecret returned error: %v", err)
	}
	if _, found := effective.Data["user"]; found {
		t.Errorf("user must not be taken from a non-vSphere provider secret")
	}
}

func TestEffectiveSecretProviderSecretMissing(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, hostSecret).Build()
	r := testReconciler(cli)

	// A credential-less host that requires fallback fails, so reconciliation can retry.
	_, err := r.effectiveSecret(hostSecret, provider)
	if err == nil {
		t.Fatal("effectiveSecret must return an error when the provider secret cannot be read")
	}
	if !strings.Contains(err.Error(), "provider secret") {
		t.Errorf("error must mention the provider secret: %v", err)
	}
}

func TestEffectiveSecretCompleteHostCredentialsSkipProviderRead(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	// No provider secret object exists; a complete host secret must not need it.
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"user":     []byte("host-user"),
		"password": []byte("host-password"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, hostSecret).Build()
	r := testReconciler(cli)

	effective, err := r.effectiveSecret(hostSecret, provider)
	if err != nil {
		t.Fatalf("effectiveSecret returned error: %v", err)
	}
	if string(effective.Data["user"]) != "host-user" || string(effective.Data["password"]) != "host-password" {
		t.Errorf("complete host credentials must be used as-is: %v", effective.Data)
	}
}

func TestValidateSecretFallsBackToProviderCredentials(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("esxi-user"),
		"password":           []byte("esxi-password"),
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.168.100.10")
	if err := r.validateSecret(host); err != nil {
		t.Fatalf("validateSecret returned error: %v", err)
	}
	if host.Status.HasCondition(SecretNotValid) {
		t.Errorf("SecretNotValid condition must not be set when the provider secret carries credentials")
	}
	if host.Secret == nil || string(host.Secret.Data["user"]) != "esxi-user" {
		t.Errorf("host.Secret must carry the effective credentials")
	}
}

func TestValidateSecretFailsWhenNoCredentialsAnywhere(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.168.100.10")
	if err := r.validateSecret(host); err != nil {
		t.Fatalf("validateSecret returned error: %v", err)
	}
	if !host.Status.HasCondition(SecretNotValid) {
		t.Errorf("SecretNotValid condition must be set when neither the host secret nor the provider secret carry credentials")
	}
}

func TestValidateAddressRejectsEndpointNotInInventory(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret2(t, "provider-secret", "test-namespace"), hostSecret).Build()
	r := testReconciler(cli)

	// The inventory host lives at a different address than the Host CR.
	hostModel := &vsphere.Host{ManagementServerIp: "10.0.0.1"}
	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.0.2.100")
	cnd := r.validateAddressForTest(host, hostModel)
	if cnd == nil {
		t.Fatal("IpNotValid condition must be set for an address that is not the inventory host")
	}
	if !strings.Contains(cnd.Message, "not an address") {
		t.Errorf("condition message %q does not explain the rule", cnd.Message)
	}
}

func TestValidateAddressAcceptsInventoryVNIC(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := providerSecret2(t, "provider-secret", "test-namespace")
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	hostModel := &vsphere.Host{
		ManagementServerIp: "10.0.0.1",
		NetworkAdapters: []vsphere.NetworkAdapter{
			{Name: "vmk1", IpAddress: "192.168.100.10"},
		},
	}
	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.168.100.10")
	if cnd := r.validateAddressForTest(host, hostModel); cnd != nil {
		t.Errorf("IpNotValid condition must not be set for an address that is a VNIC of the inventory host: %v", cnd)
	}
}

func (r *Reconciler) validateAddressForTest(host *api.Host, hostModel *vsphere.Host) *libcnd.Condition {
	_ = r.validateAddress(host, hostModel)
	return host.Status.FindCondition(IpNotValid)
}

func TestValidateAddressRejectsCustomEndpointEvenWithUserCredentials(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := providerSecret2(t, "provider-secret", "test-namespace")
	// The host secret carries its own credentials, but the address is not
	// reported by the inventory: the universal address rule rejects it.
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"user":     []byte("host-user"),
		"password": []byte("host-password"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	hostModel := &vsphere.Host{ManagementServerIp: "10.0.0.1"}
	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.0.2.100")
	cnd := r.validateAddressForTest(host, hostModel)
	if cnd == nil {
		t.Fatal("IpNotValid condition must be set for an address the inventory does not report")
	}
	if cnd.Category != Critical {
		t.Errorf("IpNotValid category = %q, want Critical", cnd.Category)
	}
}

func TestValidateSecretRejectsSecretInNonProviderNamespace(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("provider-namespace", api.ESXI)
	providerSecret := testSecret("provider-secret", "provider-namespace", nil, map[string][]byte{
		"user":               []byte("provider-user"),
		"password":           []byte("provider-password"),
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "host-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "host-namespace"}, "192.168.100.10")
	host.Namespace = "host-namespace"
	if err := r.validateSecret(host); err != nil {
		t.Fatalf("validateSecret returned error: %v", err)
	}
	cnd := host.Status.FindCondition(NamespaceNotValid)
	if cnd == nil {
		t.Fatal("NamespaceNotValid condition must be set for a secret in a namespace different from the provider")
	}
	if cnd.Category != Critical {
		t.Errorf("NamespaceNotValid category = %q, want Critical", cnd.Category)
	}
}

func TestValidateSecretProviderKeyMismatch(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("esxi-user"),
		"password":           []byte("esxi-password"),
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider":           []byte("another-provider"),
		"insecureSkipVerify": []byte("true"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.168.100.10")
	if err := r.validateSecret(host); err != nil {
		t.Fatalf("validateSecret returned error: %v", err)
	}
	cnd := host.Status.FindCondition(SecretNotValid)
	if cnd == nil {
		t.Fatal("SecretNotValid condition must be set when the secret's provider does not match the host's provider")
	}
	if cnd.Reason != DataErr {
		t.Errorf("reason = %q, want %q", cnd.Reason, DataErr)
	}
}

func TestValidateSecretProviderKeyMatchesHost(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.ESXI)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("esxi-user"),
		"password":           []byte("esxi-password"),
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.168.100.10")
	if err := r.validateSecret(host); err != nil {
		t.Fatalf("validateSecret returned error: %v", err)
	}
	if host.Status.HasCondition(SecretNotValid) {
		t.Errorf("SecretNotValid condition must not be set when the secret's provider matches the host's provider")
	}
}

func TestValidateProviderRejectsHostInNonProviderNamespace(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("provider-namespace", api.ESXI)
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider).Build()
	r := testReconciler(cli)

	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "host-namespace"}, "192.168.100.10")
	host.Namespace = "host-namespace"
	if err := r.validateProvider(host); err != nil {
		t.Fatalf("validateProvider returned error: %v", err)
	}
	cnd := host.Status.FindCondition(NamespaceNotValid)
	if cnd == nil {
		t.Fatal("NamespaceNotValid condition must be set for a host in a namespace different from the provider")
	}
	if cnd.Category != Critical {
		t.Errorf("NamespaceNotValid category = %q, want Critical", cnd.Category)
	}
}

func TestEffectiveSecretVCenterEndpointDoesNotFallBack(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.VCenter)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":     []byte("vcenter-user"),
		"password": []byte("vcenter-password"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	effective, err := r.effectiveSecret(hostSecret, provider)
	if err != nil {
		t.Fatalf("effectiveSecret returned error: %v", err)
	}
	if _, found := effective.Data["user"]; found {
		t.Errorf("user must not be taken from a vCenter provider secret")
	}
	if _, found := effective.Data["password"]; found {
		t.Errorf("password must not be taken from a vCenter provider secret")
	}
}

func TestValidateSecretVCenterEndpointRequiresHostCredentials(t *testing.T) {
	scheme := newScheme(t)
	provider := sourceProvider("test-namespace", api.VCenter)
	providerSecret := testSecret("provider-secret", "test-namespace", nil, map[string][]byte{
		"user":               []byte("vcenter-user"),
		"password":           []byte("vcenter-password"),
		"insecureSkipVerify": []byte("true"),
	})
	hostSecret := testSecret("host-secret", "test-namespace", nil, map[string][]byte{
		"provider": []byte("test-provider"),
	})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(provider, providerSecret, hostSecret).Build()
	r := testReconciler(cli)

	host := hostWithProvider(provider, core.ObjectReference{Name: "host-secret", Namespace: "test-namespace"}, "192.168.100.10")
	if err := r.validateSecret(host); err != nil {
		t.Fatalf("validateSecret returned error: %v", err)
	}
	if !host.Status.HasCondition(SecretNotValid) {
		t.Errorf("SecretNotValid condition must be set when the host secret carries no credentials and the provider is a vCenter endpoint")
	}
}
