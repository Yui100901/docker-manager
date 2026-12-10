package rerun_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/rerun"
	"github.com/moby/moby/client"
)

func docker(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, data)
	}
	return strings.TrimSpace(string(data))
}

type failedLiveStart struct {
	*rerun.MobyEngine
	restore  func()
	original string
}

func (e *failedLiveStart) StartContext(ctx context.Context, id string) error {
	if id == e.original {
		return e.MobyEngine.StartContext(ctx, id)
	}
	err := e.MobyEngine.StartContext(ctx, id)
	e.restore()
	return err
}

// Run on an isolated Engine with a local busybox:1.36.1 image. docker CLI
// supplies/inspects fixtures; all rerun mutations go through Engine API.
func TestLiveRerun(t *testing.T) {
	if os.Getenv("DM_RERUN_LIVE") != "1" {
		t.Skip("set DM_RERUN_LIVE=1 to use an isolated Docker Engine")
	}
	const image = "busybox:1.36.1"
	cli, err := client.New(client.FromEnv)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	endpoint := rerun.NewEngine(cli)
	for _, scenario := range []string{"running", "stopped", "start-failure", "health-timeout"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			var token [8]byte
			if _, err := rand.Read(token[:]); err != nil {
				t.Fatal(err)
			}
			name := "dm-rerun-test-" + hex.EncodeToString(token[:])
			n1, n2, v := name+"-a", name+"-b", name+"-data"
			for _, n := range []string{n1, n2} {
				docker(t, "network", "create", n)
				t.Cleanup(func() { docker(t, "network", "rm", n) })
			}
			docker(t, "volume", "create", v)
			t.Cleanup(func() { docker(t, "volume", "rm", v) })
			helper := func(script string) {
				docker(t, "run", "--rm", "--network", "none", "-v", v+":/data", image, "sh", "-ec", script)
			}
			helper("printf '#!/bin/sh\\nexec sleep 300\\n' > /data/start && chmod 755 /data/start && echo preserved > /data/evidence")
			args := []string{"create", "--name", name, "--network", n1, "-v", v + ":/data", "-v", "/scratch"}
			if scenario == "health-timeout" {
				args = append(args, "--health-cmd", "test -e /ready", "--health-interval", "1s", "--health-retries", "30")
			}
			original := docker(t, append(args, image, "/data/start")...)
			docker(t, "network", "connect", "--alias", "secondary", n2, original)
			if scenario != "stopped" {
				docker(t, "start", original)
			}
			if scenario == "health-timeout" {
				docker(t, "exec", original, "touch", "/ready")
				waitCtx, done := context.WithTimeout(ctx, 12*time.Second)
				err := endpoint.WaitReadyContext(waitCtx, original, true)
				done()
				if err != nil {
					t.Fatal(err)
				}
			}
			p, err := rerun.Prepare(ctx, endpoint, name)
			if err != nil {
				t.Fatal(err)
			}
			// Clean both IDs and anonymous volumes even when an assertion fails.
			t.Cleanup(func() {
				got := docker(t, "ps", "-aq", "--filter", "label="+rerun.OwnerLabel+"="+p.Owner)
				ids := append(strings.Fields(got), original)
				for _, id := range ids {
					_ = exec.Command("docker", "rm", "-fv", id).Run()
				}
				if vol := p.Volumes["/scratch"]; vol != "" {
					_ = exec.Command("docker", "volume", "rm", vol).Run()
				}
			})
			if !slices.Equal(slices.Sorted(maps.Keys(p.Networks)), []string{n1, n2}) || p.Volumes["/scratch"] == "" {
				t.Fatalf("source resources: %+v", p)
			}
			var port rerun.Engine = endpoint
			opts := rerun.Options{ReadyTimeout: 2 * time.Second}
			if scenario == "start-failure" {
				port = &failedLiveStart{endpoint, func() { helper("chmod 755 /data/start") }, original}
				opts.Before = func(_ context.Context, r rerun.Receipt) error {
					if r.Phase == rerun.Start {
						helper("chmod 644 /data/start")
					}
					return nil
				}
			}
			r, applyErr := rerun.Apply(ctx, port, p, opts)
			wantID := r.CandidateID
			if scenario == "start-failure" || scenario == "health-timeout" {
				wantID = original
				if applyErr == nil || r.Outcome != rerun.RolledBack {
					t.Fatalf("expected rollback: %+v: %v", r, applyErr)
				}
			} else if applyErr != nil || r.Outcome != rerun.Committed || wantID == original {
				t.Fatalf("expected commit: %+v: %v", r, applyErr)
			}
			after, err := endpoint.InspectContext(ctx, name)
			if err != nil || after.ID != wantID || after.State == nil || after.State.Running != p.WasRunning {
				t.Fatalf("selected %s (%v): %v", after.ID, after.State, err)
			}
			if got := fmt.Sprint(after.Config.Entrypoint, after.Config.Cmd); !strings.Contains(got, "/data/start") {
				t.Fatal(got)
			}
			actual := map[string]string{}
			for _, m := range after.Mounts {
				if m.Type == "volume" {
					actual[m.Destination] = m.Name
				}
			}
			if !maps.Equal(actual, p.Volumes) {
				t.Fatalf("volume identities changed: %v != %v", actual, p.Volumes)
			}
			if _, ok := after.NetworkSettings.Networks[n2]; !ok || len(after.NetworkSettings.Networks) != 2 {
				t.Fatal("external networks changed")
			}
			helper("test \"$(cat /data/evidence)\" = preserved")
		})
	}
}
