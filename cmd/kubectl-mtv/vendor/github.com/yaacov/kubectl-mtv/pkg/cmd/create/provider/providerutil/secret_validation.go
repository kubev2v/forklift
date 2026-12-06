package providerutil

import (
	"fmt"
	"strings"
)

// SecretBackedField describes a command flag whose value, when no --secret is
// supplied, is written into a generated provider Secret.
type SecretBackedField struct {
	// Flag is the CLI flag name as shown to the user, e.g. "--username".
	Flag string
	// Provided reports whether the user set the flag.
	Provided bool
}

// StringField returns a SecretBackedField that is considered provided when
// value is non-empty.
func StringField(flag, value string) SecretBackedField {
	return SecretBackedField{Flag: flag, Provided: value != ""}
}

// BoolField returns a SecretBackedField that is considered provided when value
// is true.
func BoolField(flag string, value bool) SecretBackedField {
	return SecretBackedField{Flag: flag, Provided: value}
}

// ValidateNoSecretBackedFields ensures that flags whose values are stored in a
// generated provider Secret are not combined with an existing --secret. When a
// secret is supplied the credentials must come from that secret, so passing the
// individual flags as well is contradictory and likely a mistake.
func ValidateNoSecretBackedFields(secret string, fields ...SecretBackedField) error {
	if secret == "" {
		return nil
	}

	provided := make([]string, 0, len(fields))
	for _, field := range fields {
		if field.Provided {
			provided = append(provided, field.Flag)
		}
	}
	if len(provided) == 0 {
		return nil
	}

	return fmt.Errorf(
		"if a secret is provided, the following flags must not be set (their values are read from the secret): %s",
		strings.Join(provided, ", "),
	)
}
