package util

import (
	"testing"

	core "k8s.io/api/core/v1"
)

// TestExtractServerName tests the extractServerName function with various address formats.
func TestExtractServerName(t *testing.T) {
	tests := []struct {
		name     string
		address  string
		expected string
	}{
		{
			name:     "IPv4 with port",
			address:  "192.168.1.1:443",
			expected: "192.168.1.1",
		},
		{
			name:     "IPv4 without port",
			address:  "192.168.1.1",
			expected: "192.168.1.1",
		},
		{
			name:     "Hostname with port",
			address:  "example.com:443",
			expected: "example.com",
		},
		{
			name:     "Hostname without port",
			address:  "example.com",
			expected: "example.com",
		},
		{
			name:     "IPv6 with brackets and port",
			address:  "[2620:52:0:2ef8:f2d4:e2ff:feea:4b6c]:443",
			expected: "2620:52:0:2ef8:f2d4:e2ff:feea:4b6c",
		},
		{
			name:     "IPv6 with brackets, no port",
			address:  "[2620:52:0:2ef8:f2d4:e2ff:feea:4b6c]",
			expected: "[2620:52:0:2ef8:f2d4:e2ff:feea:4b6c]",
		},
		{
			name:     "IPv6 loopback with port",
			address:  "[::1]:443",
			expected: "::1",
		},
		{
			name:     "IPv6 loopback without port",
			address:  "[::1]",
			expected: "[::1]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractServerName(tt.address)
			if result != tt.expected {
				t.Errorf("extractServerName(%q) = %q, want %q", tt.address, result, tt.expected)
			}
		})
	}
}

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
