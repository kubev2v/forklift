/*
Copyright 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package clusterprofile

import (
	"context"
	"crypto/tls"
	"fmt"
	"reflect"
	"testing"

	configv1 "github.com/openshift/api/config/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	utilruntime.Must(configv1.AddToScheme(scheme))
	return scheme
}

func apiserverCR(t *testing.T, tlsProfile *configv1.TLSSecurityProfile) *configv1.APIServer {
	t.Helper()
	return &configv1.APIServer{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: configv1.APIServerSpec{
			TLSSecurityProfile: tlsProfile,
		},
	}
}

// withEnv sets FORKLIFT_TLS_PROFILE for the test (restored by t.Setenv).
func withEnv(t *testing.T, value string) {
	t.Helper()
	t.Setenv(ProfileEnvVar, value)
}

// withFIPS stubs the FIPS seam.
func withFIPS(t *testing.T, enabled bool) {
	t.Helper()
	original := isFIPSEnabled
	isFIPSEnabled = func() bool { return enabled }
	t.Cleanup(func() { isFIPSEnabled = original })
}

func TestGetNamedIntermediateProfile(t *testing.T) {
	withFIPS(t, false)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{Type: configv1.TLSProfileIntermediateType})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	if p.Source != SourceApiserverCR {
		t.Errorf("Source = %q, want %q", p.Source, SourceApiserverCR)
	}
	if p.MinTLSVersion != tls.VersionTLS12 {
		t.Errorf("MinTLSVersion = %#x, want %#x", p.MinTLSVersion, tls.VersionTLS12)
	}
	wantCurves := []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384}
	if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v", p.CurvePreferences, wantCurves)
	}
	if len(p.CipherSuites) == 0 {
		t.Error("CipherSuites is empty, want the Intermediate cipher list")
	}
}

func TestGetNamedModernProfile(t *testing.T) {
	withFIPS(t, false)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{Type: configv1.TLSProfileModernType})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	if p.MinTLSVersion != tls.VersionTLS13 {
		t.Errorf("MinTLSVersion = %#x, want %#x", p.MinTLSVersion, tls.VersionTLS13)
	}
	wantCurves := []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384}
	if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v", p.CurvePreferences, wantCurves)
	}
}

func TestGetNamedOldProfileHonoredVerbatim(t *testing.T) {
	withFIPS(t, false)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{Type: configv1.TLSProfileOldType})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	if p.MinTLSVersion != tls.VersionTLS10 {
		t.Errorf("MinTLSVersion = %#x, want %#x (Old honored verbatim)", p.MinTLSVersion, tls.VersionTLS10)
	}
	if p.Source != SourceApiserverCR {
		t.Errorf("Source = %q, want %q", p.Source, SourceApiserverCR)
	}
}

func TestGetCustomProfile(t *testing.T) {
	withFIPS(t, false)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				MinTLSVersion: configv1.VersionTLS12,
				Ciphers: []string{
					"ECDHE-ECDSA-AES128-GCM-SHA256",
					"ECDHE-RSA-AES256-GCM-SHA384",
					"DESIGNEDLY-NOT-A-CIPHER",
				},
				Groups: []configv1.TLSGroup{
					configv1.TLSGroupSecP384r1,
					"not-a-group",
				},
			},
		},
	})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	if p.MinTLSVersion != tls.VersionTLS12 {
		t.Errorf("MinTLSVersion = %#x, want TLS 1.2", p.MinTLSVersion)
	}
	// Unrecognized ciphers dropped; recognized ones mapped to Go IDs.
	wantCiphers := []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	}
	if !reflect.DeepEqual(p.CipherSuites, wantCiphers) {
		t.Errorf("CipherSuites = %v, want %v", p.CipherSuites, wantCiphers)
	}
	// Unrecognized groups dropped + logged.
	wantCurves := []tls.CurveID{tls.CurveP384}
	if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v", p.CurvePreferences, wantCurves)
	}
}

func TestGetCustomProfileAbsentGroupsMeansNoOpinion(t *testing.T) {
	withFIPS(t, false)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				MinTLSVersion: configv1.VersionTLS12,
				Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
			},
		},
	})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	if p.CurvePreferences != nil {
		t.Errorf("CurvePreferences = %v, want nil (absent groups => no opinion)", p.CurvePreferences)
	}
}

func TestGetCustomProfileFIPSFiltersGroups(t *testing.T) {
	withFIPS(t, true)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				MinTLSVersion: configv1.VersionTLS12,
				Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
				Groups: []configv1.TLSGroup{
					configv1.TLSGroupX25519,
					configv1.TLSGroupSecP256r1,
					configv1.TLSGroupX25519MLKEM768,
				},
			},
		},
	})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	wantCurves := []tls.CurveID{tls.CurveP256}
	if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v (FIPS: P-curves only)", p.CurvePreferences, wantCurves)
	}
}

func TestGetNamedProfileFIPSFiltersGroups(t *testing.T) {
	withFIPS(t, true)
	for _, typ := range []configv1.TLSProfileType{
		configv1.TLSProfileOldType,
		configv1.TLSProfileIntermediateType,
		configv1.TLSProfileModernType,
	} {
		t.Run(string(typ), func(t *testing.T) {
			cr := apiserverCR(t, &configv1.TLSSecurityProfile{Type: typ})
			c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

			p := Get(context.Background(), c)
			wantCurves := []tls.CurveID{tls.CurveP256, tls.CurveP384}
			if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
				t.Errorf("CurvePreferences = %v, want %v (FIPS: P-curves only)", p.CurvePreferences, wantCurves)
			}
		})
	}
}

func TestGetCRUnreadableFallsBackToIntermediate(t *testing.T) {
	withFIPS(t, false)
	// No CR registered in the tracker → the fake client returns NotFound,
	// which resolves as vanilla Kubernetes (environment). To exercise the
	// unreadable path, use a client without the config/v1 type registered.
	scheme := runtime.NewScheme()
	c := fake.NewClientBuilder().WithScheme(scheme).Build()

	p := Get(context.Background(), c)
	// The fake client fails locally (no kind registered); that is not a
	// NotFound/NoMatch error, so the Intermediate fallback applies.
	if p.Source != SourceFallback {
		t.Errorf("Source = %q, want %q", p.Source, SourceFallback)
	}
	if p.MinTLSVersion != tls.VersionTLS12 {
		t.Errorf("MinTLSVersion = %#x, want TLS 1.2", p.MinTLSVersion)
	}
}

func TestGetMissingCRResolvesFromEnv(t *testing.T) {
	withFIPS(t, false)
	withEnv(t, "modern")
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()

	p := Get(context.Background(), c)
	if p.Source != SourceEnv {
		t.Errorf("Source = %q, want %q", p.Source, SourceEnv)
	}
	if p.MinTLSVersion != tls.VersionTLS13 {
		t.Errorf("MinTLSVersion = %#x, want TLS 1.3", p.MinTLSVersion)
	}
}

func TestGetCustomProfileAllGroupsUnrecognizedFallsBack(t *testing.T) {
	withFIPS(t, false)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				MinTLSVersion: configv1.VersionTLS12,
				Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
				Groups:        []configv1.TLSGroup{"not-a-group"},
			},
		},
	})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	// Never offer zero groups; falls back to the Intermediate profile groups.
	wantCurves := []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384}
	if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v", p.CurvePreferences, wantCurves)
	}
}

func TestGetCustomProfileAllCiphersUnrecognizedFallsBack(t *testing.T) {
	withFIPS(t, false)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				MinTLSVersion: configv1.VersionTLS12,
				Ciphers:       []string{"DESIGNEDLY-NOT-A-CIPHER"},
			},
		},
	})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	if len(p.CipherSuites) == 0 {
		t.Error("CipherSuites is empty; want the Intermediate profile ciphers")
	}
}

func TestFromEnvDefaultsToIntermediate(t *testing.T) {
	withFIPS(t, false)
	// Empty value exercises the same resolver branch as unset.
	withEnv(t, "")

	p := FromEnv()
	if p.Source != SourceDefault {
		t.Errorf("Source = %q, want %q", p.Source, SourceDefault)
	}
	if p.MinTLSVersion != tls.VersionTLS12 {
		t.Errorf("MinTLSVersion = %#x, want TLS 1.2", p.MinTLSVersion)
	}
}

func TestFromEnvModern(t *testing.T) {
	withFIPS(t, false)
	withEnv(t, "modern")

	p := FromEnv()
	if p.Source != SourceEnv {
		t.Errorf("Source = %q, want %q", p.Source, SourceEnv)
	}
	if p.MinTLSVersion != tls.VersionTLS13 {
		t.Errorf("MinTLSVersion = %#x, want TLS 1.3", p.MinTLSVersion)
	}
}

func TestFromEnvOldRejected(t *testing.T) {
	withFIPS(t, false)
	withEnv(t, "old")

	p := FromEnv()
	if p.Source != SourceFallback {
		t.Errorf("Source = %q, want %q (old is never offered)", p.Source, SourceFallback)
	}
	if p.MinTLSVersion != tls.VersionTLS12 {
		t.Errorf("MinTLSVersion = %#x, want TLS 1.2", p.MinTLSVersion)
	}
}

func TestFromEnvGarbageRejected(t *testing.T) {
	withFIPS(t, false)
	withEnv(t, "definitely-not-a-profile")

	p := FromEnv()
	if p.Source != SourceFallback {
		t.Errorf("Source = %q, want %q", p.Source, SourceFallback)
	}
	if p.MinTLSVersion != tls.VersionTLS12 {
		t.Errorf("MinTLSVersion = %#x, want TLS 1.2", p.MinTLSVersion)
	}
}

func TestFromEnvFIPSFiltersGroups(t *testing.T) {
	withFIPS(t, true)
	withEnv(t, "modern")

	p := FromEnv()
	wantCurves := []tls.CurveID{tls.CurveP256, tls.CurveP384}
	if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v (FIPS: P-curves only)", p.CurvePreferences, wantCurves)
	}
}

func TestApplianceValue(t *testing.T) {
	cases := []struct {
		name string
		p    *Profile
		want string
	}{
		{"modern (TLS 1.3 only)", &Profile{MinTLSVersion: tls.VersionTLS13}, "modern"},
		{"intermediate", &Profile{MinTLSVersion: tls.VersionTLS12}, "intermediate"},
		{"old", &Profile{MinTLSVersion: tls.VersionTLS10}, "intermediate"},
		{"nil profile", nil, "intermediate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ApplianceValue(tc.p); got != tc.want {
				t.Errorf("ApplianceValue() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGetCustomProfileFIPSAbsentGroupsPinned(t *testing.T) {
	withFIPS(t, true)
	cr := apiserverCR(t, &configv1.TLSSecurityProfile{
		Type: configv1.TLSProfileCustomType,
		Custom: &configv1.CustomTLSProfile{
			TLSProfileSpec: configv1.TLSProfileSpec{
				MinTLSVersion: configv1.VersionTLS12,
				Ciphers:       []string{"ECDHE-RSA-AES128-GCM-SHA256"},
			},
		},
	})
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cr).Build()

	p := Get(context.Background(), c)
	// An absent groups list under FIPS must not fall through to Go
	// defaults (which can negotiate non-approved hybrids); the
	// FIPS-approved Intermediate group set is pinned instead.
	wantCurves := []tls.CurveID{tls.CurveP256, tls.CurveP384}
	if !reflect.DeepEqual(p.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v (FIPS: P-curves only)", p.CurvePreferences, wantCurves)
	}
}

func ExampleProfile_String() {
	p := FromEnv()
	fmt.Println(p.Source != "")
	// Output: true
}
