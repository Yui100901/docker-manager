package diagnostics

import (
	"strings"

	"docker-manager/internal/sensitive"
)

type sensitiveProfile = sensitive.Profile

func normalizeRedactProfile(profile string, redactSecrets bool) (sensitive.Profile, error) {
	if strings.TrimSpace(profile) == "" && !redactSecrets {
		return sensitive.DefaultProfile(), nil
	}
	return sensitive.NormalizeProfile(profile, redactSecrets)
}

func redactSensitiveTextWithProfile(text string, profile sensitive.Profile) string {
	return sensitive.RedactText(text, profile)
}

func redactStringSliceWithProfile(items []string, profile sensitive.Profile) []string {
	return sensitive.RedactStringSlice(items, profile)
}
