package prune_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/prune"
	moby "github.com/moby/moby/client"
)

func TestDisposableEnginePrune(t *testing.T) {
	endpoint, marker := os.Getenv("DM_TEST_PRUNE_ENGINE"), os.Getenv("DM_TEST_PRUNE_MARKER")
	if endpoint == "" {
		t.Skip("run scripts/test-prune-live.sh to create the disposable Docker Engine")
	}
	if marker == "" || os.Getenv("DM_TEST_PRUNE_CLI") == "" {
		t.Fatal("prune fixture requires marker and tested CLI binary")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	docker := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(ctx, "docker", append([]string{"--host", endpoint}, args...)...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("docker %s: %v %s", strings.Join(args, " "), err, stderr.String())
		}
		return strings.TrimSpace(string(out))
	}
	var labels []string
	if err := json.Unmarshal([]byte(docker("info", "--format", "{{json .Labels}}")), &labels); err != nil || !slices.Contains(labels, "dm.prune.fixture="+marker) {
		t.Fatal("disposable Engine label mismatch")
	}

	client, err := moby.New(moby.WithHost(endpoint))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	engine := prune.NewClient(client)
	prefix := "dm-prune-" + marker
	const label = "dm.prune.test"
	const keep = "dm.prune.keep"
	volFresh, volBound, volDelete, volKept := prefix+"-new", prefix+"-bound", prefix+"-delete", prefix+"-keep"
	for _, v := range []string{volFresh, volBound, volDelete} {
		docker("volume", "create", "--label", label+"=yes", v)
	}
	docker("volume", "create", "--label", label+"=yes", "--label", keep+"=yes", volKept)
	oldContainer := docker("create", "--network", "none", "--name", prefix+"-start", "--label", label+"=yes", "busybox:1.36", "sleep", "120")
	// No destination tag means commit creates an untagged image without deleting a fixture tag.
	imageID := docker("commit", "--change", "LABEL "+label+"=yes", oldContainer)
	scope := prune.FilterOptions{Only: []string{"volume", "container", "image"}, Filters: []string{"label=" + label + "=yes"}, ProtectLabels: []string{keep + "=yes"}}
	plan, err := prune.Preview(ctx, engine, endpoint, scope)
	if err != nil {
		t.Fatal(err)
	}
	keys := []prune.Key{{Kind: "volume", ID: volFresh}, {Kind: "volume", ID: volBound}, {Kind: "volume", ID: volDelete}, {Kind: "image", ID: imageID}, {Kind: "container", ID: oldContainer}}
	selected, err := plan.Select(keys)
	if err != nil {
		t.Fatalf("preview omitted a fixture candidate: %v %+v", err, plan)
	}
	if _, err := plan.Select([]prune.Key{{Kind: "volume", ID: volKept}}); err == nil {
		t.Fatal("protected volume in dry run")
	}
	if plan.StoppedContainers[0].ID != oldContainer {
		t.Fatalf("unexpected container: %+v", plan.StoppedContainers)
	}
	args := []string{"--docker-host", endpoint, "prune", "--only", "volume", "--only", "container", "--only", "image", "--filter", "label=" + label + "=yes", "--protect-label", keep + "=yes", "--format", "json"}
	cmd := exec.CommandContext(ctx, os.Getenv("DM_TEST_PRUNE_CLI"), args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("CLI preview: %v %s", err, stderr.String())
	}
	var cliPlan prune.Plan
	if err = json.Unmarshal(out, &cliPlan); err != nil {
		t.Fatalf("invalid CLI JSON: %v %s", err, out)
	}
	// Compare the public JSON shape so private SDK identity snapshots are excluded.
	cliCandidates := func(p prune.Plan) string {
		v, e := json.Marshal(struct {
			Containers []prune.Container
			Images     []prune.Image
			Volumes    []prune.Volume
		}{p.StoppedContainers, p.DanglingImages, p.UnusedVolumes})
		if e != nil {
			t.Fatal(e)
		}
		return string(v)
	}
	// Status strings include elapsed wall time, so compare IDs + stable metadata.
	for i := range cliPlan.StoppedContainers {
		cliPlan.StoppedContainers[i].Status = ""
	}
	for i := range plan.StoppedContainers {
		plan.StoppedContainers[i].Status = ""
	}
	if cliCandidates(cliPlan) != cliCandidates(plan) {
		t.Fatalf("different CLI and SDK snapshots: %s / %s", cliCandidates(cliPlan), cliCandidates(plan))
	}

	output, err := exec.CommandContext(ctx, os.Getenv("DM_TEST_PRUNE_CLI"), append(args, "--apply", "--confirm")...).CombinedOutput()
	if err == nil || !bytes.Contains(output, []byte("--allow-non-atomic-delete")) {
		t.Fatalf("CLI did not reject missing non-atomic confirmation: %v %s", err, output)
	}
	for _, name := range []string{volFresh, volBound, volDelete, volKept} {
		docker("volume", "inspect", name)
	}
	docker("container", "inspect", oldContainer)
	docker("image", "inspect", imageID)

	// Four different stale candidates and one unchanged candidate exist in the same plan.
	docker("start", oldContainer)
	docker("volume", "rm", volFresh)
	docker("volume", "create", "--label", label+"=yes", "--label", "generation=2", volFresh)
	mounted := docker("create", "--network", "none", "--mount", "type=volume,source="+volBound+",target=/data", "busybox:1.36", "true")
	docker("tag", imageID, prefix+":keep")
	result, err := prune.Apply(ctx, engine, selected, prune.ApplyOptions{AllowNonAtomic: true})
	if err == nil || !reflect.DeepEqual(result.VolumesDeleted, []string{volDelete}) || len(result.ImagesDeleted) != 0 || len(result.ContainersDeleted) != 0 || len(result.Failures) != 4 || len(result.UnknownOutcomes) != 0 {
		t.Fatalf("stale candidates: %+v %v", result, err)
	}
	for _, key := range []prune.Key{{Kind: "volume", ID: volFresh}, {Kind: "volume", ID: volBound}, {Kind: "image", ID: imageID}, {Kind: "container", ID: oldContainer}} {
		found := false
		for _, failure := range result.Failures {
			if failure.ID == key.ID && failure.Kind == key.Kind && failure.Refused {
				found = true
			}
		}
		if !found {
			t.Errorf("unreported refusal: %v", key)
		}
	}
	if docker("inspect", "--format", "{{.State.Running}}", oldContainer) != "true" {
		t.Fatal("started container did not survive")
	}
	if docker("volume", "inspect", "--format", "{{index .Labels \"generation\"}}", volFresh) != "2" {
		t.Fatal("replacement volume did not survive")
	}
	docker("volume", "inspect", volBound, volKept)
	docker("image", "inspect", prefix+":keep")
	follow, err := prune.Preview(ctx, engine, endpoint, scope)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(follow.VolumeReferences[volBound], mounted) {
		t.Fatalf("missing stopped container mount: %+v", follow.VolumeReferences)
	}

	// The shell fixture creates BuildKit source records. Choose a local source record
	// that isn't shared with an image to exercise actually confirmed exact-ID pruning.
	cache, err := prune.Preview(ctx, engine, endpoint, prune.FilterOptions{Only: []string{"build-cache"}})
	if err != nil {
		t.Fatal(err)
	}
	var cacheID string
	for _, item := range cache.BuildCaches {
		if item.Type == "source.local" {
			cacheID = item.ID
			break
		}
	}
	if cacheID == "" {
		t.Fatalf("no inactive local BuildKit source in fixture: %+v", cache.BuildCaches)
	}
	single, err := cache.Select([]prune.Key{{Kind: "build-cache", ID: cacheID}})
	if err != nil {
		t.Fatal(err)
	}
	deleted, err := prune.Apply(ctx, engine, single, prune.ApplyOptions{})
	if err != nil || !reflect.DeepEqual(deleted.BuildCachesDeleted, []string{cacheID}) || len(deleted.UnknownOutcomes) > 0 || len(deleted.Failures) > 0 {
		t.Fatalf("exact cache removal: %+v %v", deleted, err)
	}
	t.Logf("CLI/SDK candidates=%d confirmed volumes=%d refused/changed=%d stopped-container mount=%s cache=%s", len(keys), len(result.VolumesDeleted), len(result.Failures), mounted, cacheID)
}
