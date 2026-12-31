package vsphere

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// UUIDToVMwareSerial converts a UUID string to VMware serial format
// Input: "422c6a2a-5ea9-1083-39f3-3b140fffb444"
// Output: "VMware-42 2c 6a 2a 5e a9 10 83-39 f3 3b 14 0f ff b4 44"
func UUIDToVMwareSerial(uuid string) string {
	// Validate UUID format using regex
	uuidRegex := regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	if !uuidRegex.MatchString(uuid) {
		// Fallback to original UUID if it doesn't match the expected format
		return uuid
	}

	// Remove hyphens from UUID
	cleanUUID := strings.ReplaceAll(uuid, "-", "")

	// Convert to lowercase for consistency
	cleanUUID = strings.ToLower(cleanUUID)

	// Insert spaces every 2 characters
	var spacedUUID strings.Builder
	for i := 0; i < len(cleanUUID); i += 2 {
		if i > 0 {
			spacedUUID.WriteString(" ")
		}
		spacedUUID.WriteString(cleanUUID[i : i+2])
	}

	// Split the spaced string into two parts
	spacedString := spacedUUID.String()
	firstPart := spacedString[:23]  // "42 2c 6a 2a 5e a9 10 83"
	secondPart := spacedString[24:] // "39 f3 3b 14 0f ff b4 44"

	// Combine with VMware prefix and separator
	return fmt.Sprintf("VMware-%s-%s", firstPart, secondPart)
}

// firmwareUUID reverses the first three fields of a VMware config.uuid when
// the VM hardware version is 13 or later. Older versions present config.uuid unchanged.
// Input:  "42060c01-54d6-02cc-a466-1c6f2018d2db", "vmx-13"
// Output: "010c0642-d654-cc02-a466-1c6f2018d2db"
func firmwareUUID(uuid, hardwareVersion string) string {
	if !smbiosUUIDSwapped(hardwareVersion) {
		return uuid
	}
	uuidRegex := regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	if !uuidRegex.MatchString(uuid) {
		return uuid
	}
	h := strings.ToLower(strings.ReplaceAll(uuid, "-", ""))
	rev := func(s string) string {
		out := make([]byte, len(s))
		for i := 0; i < len(s); i += 2 {
			out[len(s)-2-i] = s[i]
			out[len(s)-1-i] = s[i+1]
		}
		return string(out)
	}
	return fmt.Sprintf("%s-%s-%s-%s-%s", rev(h[0:8]), rev(h[8:12]), rev(h[12:16]), h[16:20], h[20:32])
}

// smbiosUUIDSwapped reports whether this hardware version presents the
// SMBIOS UUID with the first three fields reversed. vSphere reports the
// version as "vmx-13".
func smbiosUUIDSwapped(hardwareVersion string) bool {
	v := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(hardwareVersion)), "vmx-")
	n, err := strconv.Atoi(v)
	return err == nil && n >= 13
}
