package sensitive

import (
	"strings"
	"testing"
)

func TestDefaultProfileAndDynamicWriter(t *testing.T) {
	t.Cleanup(func() { SetDefaultProfile(ProfileNone) })
	var output strings.Builder
	writer := NewDynamicWriter(&output)

	SetDefaultProfile(ProfileNone)
	_, _ = writer.Write([]byte("Authorization: Basic dXNlcjpwYXNz\n"))
	SetDefaultProfile(ProfileBasic)
	_, _ = writer.Write([]byte("Authorization: Basic dXNlcjpwYXNz\n"))

	got := output.String()
	if strings.Count(got, "dXNlcjpwYXNz") != 1 || !strings.Contains(got, RedactedValue) {
		t.Fatalf("dynamic output = %q, want one default leak and one redacted token", got)
	}
}
