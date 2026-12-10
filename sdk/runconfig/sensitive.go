package runconfig

import (
	"strings"

	"github.com/Yui100901/docker-manager/sdk/sensitive"
)

func redactArguments(args []string, profile sensitive.Profile) []string {
	out := copyStringSlice(args)
	if profile == sensitive.ProfileNone {
		return out
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") {
			flag, _, hasValue := strings.Cut(arg, "=")
			if sensitive.IsSensitiveKey(strings.TrimLeft(flag, "-"), profile) {
				if hasValue {
					out[i] = flag + "=" + sensitive.RedactedValue
				} else if i+1 < len(args) {
					i++
					out[i] = sensitive.RedactedValue
				}
				continue
			}
		}
		out[i] = sensitive.RedactText(arg, profile)
	}
	return out
}
