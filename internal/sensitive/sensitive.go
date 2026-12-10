package sensitive

import (
	"io"
	"sync"
	"sync/atomic"

	sdk "github.com/Yui100901/docker-manager/sdk/sensitive"
)

type Profile = sdk.Profile

const (
	RedactedValue = sdk.RedactedValue
	ProfileNone   = sdk.ProfileNone
	ProfileBasic  = sdk.ProfileBasic
	ProfileStrict = sdk.ProfileStrict
)

var defaultProfile atomic.Uint32

const (
	profileNoneValue uint32 = iota
	profileBasicValue
	profileStrictValue
)

// SetDefaultProfile changes the process-wide output policy. The CLI executes
// one command per process; atomic storage also keeps package tests and report
// rendering race-free.
func SetDefaultProfile(profile Profile) {
	switch profile {
	case ProfileBasic:
		defaultProfile.Store(profileBasicValue)
	case ProfileStrict:
		defaultProfile.Store(profileStrictValue)
	default:
		defaultProfile.Store(profileNoneValue)
	}
}

func DefaultProfile() Profile {
	switch defaultProfile.Load() {
	case profileBasicValue:
		return ProfileBasic
	case profileStrictValue:
		return ProfileStrict
	default:
		return ProfileNone
	}
}

type dynamicWriter struct {
	out io.Writer
	mu  sync.Mutex
}

// NewDynamicWriter redacts each write using the profile active at write time.
// This lets persistent CLI logging be configured before command flags are
// resolved without buffering sensitive log output.
func NewDynamicWriter(out io.Writer) io.Writer {
	if out == nil {
		out = io.Discard
	}
	return &dynamicWriter{out: out}
}

func (w *dynamicWriter) Write(p []byte) (int, error) {
	redacted := []byte(RedactText(string(p), DefaultProfile()))
	w.mu.Lock()
	defer w.mu.Unlock()
	_, err := w.out.Write(redacted)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func NormalizeProfile(value string, redactSecrets bool) (Profile, error) {
	return sdk.NormalizeProfile(value, redactSecrets)
}

func IsSensitiveKey(key string, profile Profile) bool {
	return sdk.IsSensitiveKey(key, profile)
}

func RedactEnvValue(env string, profile Profile) string {
	return sdk.RedactEnvValue(env, profile)
}

func RedactStringMap(values map[string]string, profile Profile) map[string]string {
	return sdk.RedactStringMap(values, profile)
}

func RedactText(text string, profile Profile) string {
	return sdk.RedactText(text, profile)
}

func RedactValue(value any, profile Profile) any {
	return sdk.RedactValue(value, profile)
}

func RedactStringSlice(items []string, profile Profile) []string {
	return sdk.RedactStringSlice(items, profile)
}
