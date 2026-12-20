package util

import (
	"encoding/base64"
	"regexp"
	"strings"

	core "k8s.io/api/core/v1"
)

// Redacted is the placeholder substituted for secret values.
const Redacted = "[REDACTED]"

// Shortest secret value that is redacted verbatim. Replacing shorter
// strings would also mangle unrelated parts of a message; credentials
// embedded in a URL are still covered by the userinfo redaction below.
const minRedactedValueLen = 4

// Cap for a redacted message so a pathological error cannot carry
// unbounded data into a user-visible condition.
const maxRedactedMessageLen = 1024

// nonSensitiveKeys holds secret keys whose values carry no credentials.
// Skipping them keeps validation messages readable.
var nonSensitiveKeys = map[string]struct{}{
	"insecure":           {},
	"insecureSkipVerify": {},
}

// userinfoPattern matches the `user[:password]@` part of a URL.
var userinfoPattern = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)([^/@\s]+)@`)

// RedactSecret redacts the data values of secret from message.
//
// Errors reported by provider clients can embed the credentials they were
// issued with — verbatim, in a URL, or base64-encoded in an HTTP header —
// and such errors end up in user-visible validation conditions. Every
// representation of a secret value is replaced with Redacted, URL userinfo
// is dropped even when it does not match a value verbatim, and the result
// is capped in length. A nil secret leaves the message (still capped)
// unchanged.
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
