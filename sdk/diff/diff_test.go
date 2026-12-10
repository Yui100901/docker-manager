package diff_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/diff"
	"github.com/Yui100901/docker-manager/sdk/sensitive"
	"github.com/moby/moby/api/types/container"
)

type inspectorFunc func(context.Context, string) (container.InspectResponse, error)

func (f inspectorFunc) InspectContainer(ctx context.Context, name string) (container.InspectResponse, error) {
	return f(ctx, name)
}

func TestDiffGolden(t *testing.T) {
	var fixture struct {
		Left, Right container.InspectResponse
		Expected    diff.Report
	}
	data, err := os.ReadFile("testdata/inspect.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	opts := diff.Options{Endpoint: "fixture", RedactProfile: sensitive.ProfileStrict}
	got, err := diff.Compare("left", "right", fixture.Left, fixture.Right, opts)
	if err != nil || !reflect.DeepEqual(got, fixture.Expected) {
		t.Fatalf("Compare: %+v, %v", got, err)
	}
	if fixture.Left.Config.Env[0] != "PASSWORD=old-private" {
		t.Fatal("mutated source configuration")
	}
	calls := atomic.Int32{}
	client := inspectorFunc(func(ctx context.Context, name string) (container.InspectResponse, error) {
		calls.Add(1)
		if name == "left" {
			return fixture.Left, nil
		}
		if name == "right" {
			return fixture.Right, nil
		}
		return container.InspectResponse{}, errors.New("unexpected name")
	})
	got, err = diff.Inspect(t.Context(), client, "left", "right", opts)
	if err != nil || !reflect.DeepEqual(got, fixture.Expected) || calls.Load() != 2 {
		t.Fatalf("Inspect: %+v, %v, calls=%d", got, err, calls.Load())
	}
	_, err = diff.Inspect(t.Context(), client, "left", "right", diff.Options{RedactProfile: "typo"})
	if err == nil || calls.Load() != 2 {
		t.Fatal("invalid redaction policy should be rejected before reading")
	}
}

func TestDiffCancelsOutstandingRead(t *testing.T) {
	failure := errors.New("inspector failed")
	started := make(chan struct{})
	client := inspectorFunc(func(ctx context.Context, id string) (container.InspectResponse, error) {
		if id == "left" {
			<-started
			return container.InspectResponse{}, failure
		}
		close(started)
		<-ctx.Done()
		return container.InspectResponse{}, ctx.Err()
	})
	_, err := diff.Inspect(t.Context(), client, "left", "right", diff.Options{})
	if !errors.Is(err, failure) || !strings.Contains(err.Error(), "left") {
		t.Fatalf("Inspect: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = diff.Inspect(ctx, inspectorFunc(func(context.Context, string) (container.InspectResponse, error) {
		t.Error("unexpected read after cancellation")
		return container.InspectResponse{}, nil
	}), "left", "right", diff.Options{})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
