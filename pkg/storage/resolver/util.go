package resolver

import (
	"fmt"
	"strings"
)

// EnsureScheme prepends "https://" to host if it has no URL scheme.
// This lets a single secret's STORAGE_HOSTNAME work for both plugins that
// require a scheme (csiVolumeImport) and plugins/drivers that accept a bare
// host (xcopy → Trident's ManagementLIF).
func EnsureScheme(host string) string {
	if host == "" || strings.Contains(host, "://") {
		return host
	}
	return "https://" + host
}

// NAAFromVML returns the NAA type 6 identifier embedded at hex positions 10-42 of a "vml.<hex>" device name.
func NAAFromVML(vml string) (string, error) {
	hex := strings.TrimPrefix(vml, "vml.")
	if len(hex) < 42 {
		return "", fmt.Errorf("VML string too short to contain NAA: %s", vml)
	}
	naa := hex[10:42]
	if !strings.HasPrefix(naa, "6") {
		return "", fmt.Errorf("VML does not contain NAA type 6 identifier: %s", vml)
	}
	return naa, nil
}
