package providerutil

import (
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// ParseSecretRef splits an optional "namespace/name" secret reference into its
// name and namespace. When no namespace is present, defaultNamespace is used.
// A value is only treated as "namespace/name" when both parts are non-empty.
func ParseSecretRef(secret, defaultNamespace string) (name, namespace string) {
	if secret == "" {
		return "", defaultNamespace
	}

	secretNamespace, secretName, found := strings.Cut(secret, "/")
	if found && secretNamespace != "" && secretName != "" {
		return secretName, secretNamespace
	}

	return secret, defaultNamespace
}

// SecretObjectReference builds the Secret reference for a value passed via
// --secret, supporting both "name" and "namespace/name" forms. The provider
// namespace is used when no secret namespace is given.
func SecretObjectReference(secret, defaultNamespace string) corev1.ObjectReference {
	name, namespace := ParseSecretRef(secret, defaultNamespace)
	return corev1.ObjectReference{
		Name:      name,
		Namespace: namespace,
	}
}
