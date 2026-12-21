package main

import (
	"strings"
	"testing"
)

func TestTargetVolume(t *testing.T) {
	// Package-level flags are shared across tests in this package. Save and
	// restore them so other suites are not affected.
	origName, origHandle, origAttrs := pvName, pvVolumeHandle, pvVolumeAttributes
	t.Cleanup(func() {
		pvName, pvVolumeHandle, pvVolumeAttributes = origName, origHandle, origAttrs
	})

	tests := []struct {
		name       string
		pvName     string
		pvHandle   string
		pvAttrs    string
		wantErr    string
		wantName   string
		wantHandle string
		wantAttrs  map[string]string
	}{
		{
			name:     "missing pv name",
			pvHandle: "handle-1",
			wantErr:  "--pv-name and --pv-volume-handle are required",
		},
		{
			name:     "missing pv volume handle",
			pvName:   "pv-1",
			wantErr:  "--pv-name and --pv-volume-handle are required",
		},
		{
			name:     "malformed attributes",
			pvName:   "pv-1",
			pvHandle: "handle-1",
			pvAttrs:  "{",
			wantErr:  "failed to parse --pv-volume-attributes",
		},
		{
			name:       "empty attributes",
			pvName:     "pv-1",
			pvHandle:   "handle-1",
			pvAttrs:    "",
			wantName:   "pv-1",
			wantHandle: "handle-1",
			wantAttrs:  map[string]string{},
		},
		{
			name:       "json null attributes",
			pvName:     "pv-1",
			pvHandle:   "handle-1",
			pvAttrs:    "null",
			wantName:   "pv-1",
			wantHandle: "handle-1",
			wantAttrs:  map[string]string{},
		},
		{
			name:       "empty object attributes",
			pvName:     "pv-1",
			pvHandle:   "handle-1",
			pvAttrs:    "{}",
			wantName:   "pv-1",
			wantHandle: "handle-1",
			wantAttrs:  map[string]string{},
		},
		{
			name:       "valid attributes",
			pvName:     "pv-1",
			pvHandle:   "handle-1",
			pvAttrs:    `{"backend":"array-1","pool":"p0"}`,
			wantName:   "pv-1",
			wantHandle: "handle-1",
			wantAttrs:  map[string]string{"backend": "array-1", "pool": "p0"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pvName = tt.pvName
			pvVolumeHandle = tt.pvHandle
			pvVolumeAttributes = tt.pvAttrs

			got, err := targetVolume()
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("expected error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.Name != tt.wantName || got.VolumeHandle != tt.wantHandle {
				t.Fatalf("got name/handle %q/%q, want %q/%q", got.Name, got.VolumeHandle, tt.wantName, tt.wantHandle)
			}
			if len(got.VolumeAttributes) != len(tt.wantAttrs) {
				t.Fatalf("got attributes %#v, want %#v", got.VolumeAttributes, tt.wantAttrs)
			}
			for k, v := range tt.wantAttrs {
				if got.VolumeAttributes[k] != v {
					t.Fatalf("attribute %q: got %q, want %q", k, got.VolumeAttributes[k], v)
				}
			}
		})
	}
}
