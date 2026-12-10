package restore

import (
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
)

func TestUnsafeRestoreSystemPathOverrides(t *testing.T) {
	t.Run("nil uses daemon defaults", func(t *testing.T) {
		if risks := UnsafeHostConfig(basicRestoreInspect("demo")); len(risks) != 0 {
			t.Fatalf("UnsafeHostConfig() = %#v, want no risks", risks)
		}
	})

	t.Run("defaults and stricter superset are safe", func(t *testing.T) {
		inspect := basicRestoreInspect("demo")
		inspect.HostConfig.MaskedPaths = append([]string(nil), restoreDefaultMaskedPaths...)
		inspect.HostConfig.MaskedPaths = append(inspect.HostConfig.MaskedPaths, restoreDefaultReadonlyPaths[0], "/extra/masked")
		inspect.HostConfig.ReadonlyPaths = append([]string(nil), restoreDefaultReadonlyPaths[1:]...)
		inspect.HostConfig.ReadonlyPaths = append(inspect.HostConfig.ReadonlyPaths, "/extra/read-only")
		if risks := UnsafeHostConfig(inspect); len(risks) != 0 {
			t.Fatalf("UnsafeHostConfig() = %#v, want no risks", risks)
		}
	})

	t.Run("masked path cannot be downgraded", func(t *testing.T) {
		inspect := basicRestoreInspect("demo")
		inspect.HostConfig.MaskedPaths = append([]string(nil), restoreDefaultMaskedPaths[1:]...)
		inspect.HostConfig.ReadonlyPaths = append([]string(nil), restoreDefaultReadonlyPaths...)
		inspect.HostConfig.ReadonlyPaths = append(inspect.HostConfig.ReadonlyPaths, restoreDefaultMaskedPaths[0])
		risks := strings.Join(UnsafeHostConfig(inspect), "\n")
		if !strings.Contains(risks, "downgraded to read-only") {
			t.Fatalf("UnsafeHostConfig() = %q, want downgrade risk", risks)
		}
	})
}

func basicRestoreInspect(name string) container.InspectResponse {
	return container.InspectResponse{
		Name:       "/" + name,
		Config:     &container.Config{Image: "busybox:latest"},
		HostConfig: &container.HostConfig{},
	}
}
