package populator

import (
	"testing"
)

func TestEnvBool(t *testing.T) {
	tests := []struct {
		name string
		val  string
		want bool
	}{
		{name: "unset", val: "", want: false},
		{name: "lowercase true", val: "true", want: true},
		{name: "True", val: "True", want: true},
		{name: "TRUE", val: "TRUE", want: true},
		{name: "one", val: "1", want: true},
		{name: "false", val: "false", want: false},
		{name: "False", val: "False", want: false},
		{name: "FALSE", val: "FALSE", want: false},
		{name: "zero", val: "0", want: false},
		{name: "garbage", val: "yes", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TEST_ENV_BOOL", tt.val)
			if got := envBool("TEST_ENV_BOOL"); got != tt.want {
				t.Fatalf("envBool(%q) = %v, want %v", tt.val, got, tt.want)
			}
		})
	}
}
