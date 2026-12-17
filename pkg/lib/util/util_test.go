package util

import (
	"testing"

	core "k8s.io/api/core/v1"
)

// TestSecretWithFallback tests that missing keys are filled from the fallback,
// existing values win, and the input secret is not mutated.
func TestSecretWithFallback(t *testing.T) {
	secret := &core.Secret{Data: map[string][]byte{
		"user":               []byte("host-user"),
		"password":           []byte(""),
		"insecureSkipVerify": []byte("false"),
	}}
	fallback := &core.Secret{Data: map[string][]byte{
		"user":               []byte("fallback-user"),
		"password":           []byte("fallback-password"),
		"insecureSkipVerify": []byte("true"),
	}}
	merged := SecretWithFallback(secret, fallback, "user", "password", "insecureSkipVerify")
	if string(merged.Data["user"]) != "host-user" {
		t.Errorf("user = %q, want host-user (existing value wins)", merged.Data["user"])
	}
	if string(merged.Data["password"]) != "fallback-password" {
		t.Errorf("password = %q, want fallback-password (empty value filled)", merged.Data["password"])
	}
	if string(merged.Data["insecureSkipVerify"]) != "false" {
		t.Errorf("insecureSkipVerify = %q, want false (existing value wins)", merged.Data["insecureSkipVerify"])
	}
	if len(secret.Data["password"]) != 0 {
		t.Errorf("input secret was mutated")
	}
}

// TestSecretWithFallbackNilFallback ensures a nil fallback returns a copy of
// the secret unchanged.
func TestSecretWithFallbackNilFallback(t *testing.T) {
	secret := &core.Secret{Data: map[string][]byte{
		"user": []byte("host-user"),
	}}
	merged := SecretWithFallback(secret, nil, "user", "password")
	if string(merged.Data["user"]) != "host-user" {
		t.Errorf("user = %q, want host-user", merged.Data["user"])
	}
	if _, found := merged.Data["password"]; found {
		t.Errorf("password must not be invented from a nil fallback")
	}
}
