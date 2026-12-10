package restore

import (
	"errors"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

func TestInspectionOnlyMediaRefusedBeforeContactingDaemon(t *testing.T) {
	a := &bundle.Archive{Checksum: "missing"}
	engine := &MobyEngine{}
	if _, err := Prepare(t.Context(), engine, a, Options{}); !errors.Is(err, bundle.ErrChecksum) {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := ApplyReviewed(t.Context(), engine, "", a, nil, Options{}); !errors.Is(err, bundle.ErrChecksum) {
		t.Fatalf("ApplyReviewed: %v", err)
	}
}
