package reverse

import (
	"strings"
	"testing"
)

// A dry run must never call the Engine. Its nil embedded port will panic on any use.
type fakeRerunService struct{ rerunDockerService }

func TestRerunRejectsNonPositiveReadyTimeout(t *testing.T) {
	cmd := NewRerunCommand()
	cmd.SetArgs([]string{"demo", "--dry-run", "--ready-timeout=0s"})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "--ready-timeout") {
		t.Fatalf("Execute() error = %v", err)
	}
}
