package resolver

import "testing"

func TestEnsureScheme(t *testing.T) {
	tests := []struct{ host, want string }{
		{"10.46.246.90", "https://10.46.246.90"},
		{"host:8080", "https://host:8080"},
		{"https://host", "https://host"},
		{"http://host:8080", "http://host:8080"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := EnsureScheme(tt.host); got != tt.want {
			t.Errorf("EnsureScheme(%q) = %q, want %q", tt.host, got, tt.want)
		}
	}
}

func TestNAAFromVML(t *testing.T) {
	got, err := NAAFromVML("vml.020001000060000970000197900046533030334545535946202020")
	if err != nil || got != "60000970000197900046533030334545" {
		t.Errorf("NAAFromVML() = %q, %v", got, err)
	}
	for _, bad := range []string{"vml.0200", "vml.02000100005000097000019790004653303033454553594620202"} {
		if _, err := NAAFromVML(bad); err == nil {
			t.Errorf("NAAFromVML(%q) expected error", bad)
		}
	}
}
