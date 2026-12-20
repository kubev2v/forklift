package util

import (
	"encoding/base64"
	"strings"
	"testing"

	core "k8s.io/api/core/v1"
)

// TestRedactSecret asserts that every representation of a secret value —
// verbatim, in URL userinfo, or base64-encoded — is redacted from a
// message, while non-sensitive flags stay readable, short values are left
// alone, and the result is capped in length.
func TestRedactSecret(t *testing.T) {
	secret := &core.Secret{
		Data: map[string][]byte{
			"user":               []byte("admin"),
			"password":           []byte("sup3rs3cret"),
			"token":              []byte("sha256~AbCdEf1234567890"),
			"insecureSkipVerify": []byte("false"),
		},
	}

	cases := []struct {
		name    string
		message string
		want    string
	}{
		{
			name:    "redacts values verbatim",
			message: "auth failed for admin with password sup3rs3cret",
			want:    "auth failed for [REDACTED] with password [REDACTED]",
		},
		{
			name:    "redacts URL userinfo",
			message: `Get "https://admin:sup3rs3cret@vcenter/sdk": dial tcp: unreachable`,
			want:    `Get "https://[REDACTED]@vcenter/sdk": dial tcp: unreachable`,
		},
		{
			name:    "redacts URL userinfo not present in the secret",
			message: `connect to https://someone:else@example.com failed`,
			want:    `connect to https://[REDACTED]@example.com failed`,
		},
		{
			name:    "redacts base64 encoded values",
			message: "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("sup3rs3cret")),
			want:    "Authorization: Basic [REDACTED]",
		},
		{
			name:    "keeps non-sensitive flags readable",
			message: "insecureSkipVerify=false is not a credential",
			want:    "insecureSkipVerify=false is not a credential",
		},
		{
			name:    "does not touch unrelated text",
			message: "connection refused by 10.0.0.1:443",
			want:    "connection refused by 10.0.0.1:443",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := RedactSecret(tt.message, secret); got != tt.want {
				t.Errorf("RedactSecret(%q) = %q, want %q", tt.message, got, tt.want)
			}
		})
	}
}

func TestRedactSecretEdgeCases(t *testing.T) {
	t.Run("nil secret leaves the message unchanged", func(t *testing.T) {
		if got := RedactSecret("unchanged", nil); got != "unchanged" {
			t.Errorf("RedactSecret with nil secret = %q, want %q", got, "unchanged")
		}
	})

	t.Run("empty data leaves the message unchanged", func(t *testing.T) {
		if got := RedactSecret("unchanged", &core.Secret{}); got != "unchanged" {
			t.Errorf("RedactSecret with empty secret = %q, want %q", got, "unchanged")
		}
	})

	t.Run("leaves short values alone", func(t *testing.T) {
		secret := &core.Secret{Data: map[string][]byte{"user": []byte("ab")}}
		const message = "password ab rejected"
		if got := RedactSecret(message, secret); got != message {
			t.Errorf("RedactSecret = %q, want %q", got, message)
		}
	})

	t.Run("caps the message length", func(t *testing.T) {
		message := strings.Repeat("x", maxRedactedMessageLen) + " tail"
		if got := RedactSecret(message, nil); len(got) != maxRedactedMessageLen {
			t.Errorf("RedactSecret length = %d, want %d", len(got), maxRedactedMessageLen)
		}
	})
}
