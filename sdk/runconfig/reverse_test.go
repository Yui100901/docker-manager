package runconfig_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"github.com/moby/moby/api/types/container"
)

type inspectFunc func(context.Context, string) (container.InspectResponse, error)

func (f inspectFunc) InspectContext(ctx context.Context, id string) (container.InspectResponse, error) {
	return f(ctx, id)
}

func TestReverseReturnsIndependentRedactedConfiguration(t *testing.T) {
	var info container.InspectResponse
	var golden []string
	for name, dest := range map[string]any{"inspect.json": &info, "command.strict.json": &golden} {
		data, err := os.ReadFile("testdata/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(data, dest); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	endpoint := inspectFunc(func(got context.Context, ref string) (container.InspectResponse, error) {
		if got != ctx || ref != "checkout" {
			t.Fatalf("unexpected inspect %v %s", got, ref)
		}
		return info, nil
	})
	result, err := runconfig.Reverse(ctx, endpoint, "checkout", runconfig.Options{RedactProfile: "strict", PreserveVolumes: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Command, golden) || result.Command[result.ImageArgIndex] != info.Config.Image {
		t.Fatalf("command: %#v", result.Command)
	}
	if !slices.Equal(result.Networks, []string{"back-net", "front-net"}) || !slices.Equal(result.NamedVolumes, []string{"shared"}) || result.ContainerID != info.ID {
		t.Fatalf("identity and resources: %+v", result)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"fixture-token", "fixture-secret", "fixture-argument", "fixture-log-key"} {
		if bytes.Contains(encoded, []byte(secret)) {
			t.Fatalf("redaction missed %s", secret)
		}
	}
	result.Compose.Command[0] = "changed"
	if info.Config.Cmd[0] != "serve" || info.Config.Cmd[4] != "fixture-argument" {
		t.Fatal("inspection was modified")
	}
}

func TestReverseValidatesAndPropagatesErrors(t *testing.T) {
	ctx := context.Background()
	fail := errors.New("engine unavailable")
	endpoint := inspectFunc(func(context.Context, string) (container.InspectResponse, error) {
		return container.InspectResponse{}, fail
	})
	if _, err := runconfig.Reverse(ctx, endpoint, "demo", runconfig.Options{}); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	for _, r := range []struct {
		c    runconfig.Inspector
		ref  string
		opts runconfig.Options
	}{{nil, "demo", runconfig.Options{}}, {endpoint, "", runconfig.Options{}}, {endpoint, "demo", runconfig.Options{RedactProfile: "typo"}}} {
		if _, err := runconfig.Reverse(ctx, r.c, r.ref, r.opts); err == nil || errors.Is(err, fail) {
			t.Fatal("did not reject input before inspection")
		}
	}
	if _, err := runconfig.Normalize(ctx, container.InspectResponse{}, runconfig.Options{}); !errors.Is(err, runconfig.ErrIncompleteInspect) {
		t.Fatal(err)
	}
	info := container.InspectResponse{Config: &container.Config{}, HostConfig: &container.HostConfig{}}
	if _, err := runconfig.Normalize(ctx, info, runconfig.Options{RedactProfile: "typo"}); err == nil {
		t.Fatal("invalid profile accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := runconfig.Reverse(cancelled, endpoint, "demo", runconfig.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := runconfig.Normalize(cancelled, info, runconfig.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	during, cancelDuring := context.WithCancel(ctx)
	defer cancelDuring()
	endpoint = func(context.Context, string) (container.InspectResponse, error) { cancelDuring(); return info, nil }
	if _, err := runconfig.Reverse(during, endpoint, "demo", runconfig.Options{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
