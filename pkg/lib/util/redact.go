package util

import (
	"encoding/base64"
	"regexp"
	"strings"

	core "k8s.io/api/core/v1"
)

// Redacted is the placeholder substituted for secret values.
const Redacted = "[REDACTED]"

// Shortest secret value redacted verbatim; shorter strings would mangle
// unrelated parts of a message.
const minRedactedValueLen = 4

// Cap for a redacted message; errors can carry unbounded data.
const maxRedactedMessageLen = 1024

// nonSensitiveKeys are skipped to keep validation messages readable.
var nonSensitiveKeys = map[string]struct{}{
	"insecure":           {},
	"insecureSkipVerify": {},
}

// userinfoPattern matches the `user[:password]@` part of a URL.
var userinfoPattern = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/@\s]+)@`)

// RedactSecret redacts every representation of the secret's values in
// message — verbatim, base64-encoded, or embedded in a URL — so client
// errors carrying credentials do not leak into user-visible conditions.
func RedactSecret(message string, secret *core.Secret) string {
	if len(message) > maxRedactedMessageLen {
		message = message[:maxRedactedMessageLen]
	}
	if secret == nil || len(secret.Data) == 0 {
		return message
	}
	message = userinfoPattern.ReplaceAllString(message, "${1}"+Redacted+"@")
	for key, value := range secret.Data {
		if _, skip := nonSensitiveKeys[key]; skip {
			continue
		}
		message = redactValue(message, value)
		message = redactValue(message, []byte(base64.StdEncoding.EncodeToString(value)))
	}
	return message
}

// redactValue replaces every occurrence of value in message with Redacted.
func redactValue(message string, value []byte) string {
	if len(value) < minRedactedValueLen {
		return message
	}
	return strings.ReplaceAll(message, string(value), Redacted)
}
