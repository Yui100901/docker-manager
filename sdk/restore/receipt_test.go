package restore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
)

// The embedded Engine panics if a test takes an unexpected Docker path.
type receiptEngine struct {
	daemonID string
	Engine
	containers map[string]container.InspectResponse
	images     map[string]string
	net        network.Inspect
	vol        volume.Volume
	writes     int
}

func (e *receiptEngine) ListContainers(context.Context, bool) ([]container.Summary, error) {
	return nil, nil
}
func (e *receiptEngine) ImageExists(_ context.Context, ref string) (bool, error) {
	_, ok := e.images[ref]
	return ok, nil
}
func (e *receiptEngine) ImageIdentity(_ context.Context, ref string) (string, error) {
	if id, ok := e.images[ref]; ok {
		return id, nil
	}
	return "", cerrdefs.ErrNotFound
}
func (e *receiptEngine) InspectNetwork(context.Context, string) (network.Inspect, error) {
	return e.net, nil
}
func (e *receiptEngine) InspectVolume(context.Context, string) (volume.Volume, error) {
	return e.vol, nil
}
func (e *receiptEngine) InspectContainer(_ context.Context, id string) (container.InspectResponse, error) {
	for _, c := range e.containers {
		if c.ID == id || normalizeContainerName(c.Name) == id {
			return c, nil
		}
	}
	return container.InspectResponse{}, cerrdefs.ErrNotFound
}
func (e *receiptEngine) ContainerExists(ctx context.Context, id string) (bool, error) {
	_, err := e.InspectContainer(ctx, id)
	return err == nil, nil
}
func (e *receiptEngine) CreateContainer(_ context.Context, c container.InspectResponse, name string) (string, error) {
	e.writes++
	c.ID = "new-id"
	c.Name = "/" + name
	e.containers[c.ID] = c
	return c.ID, nil
}
func (e *receiptEngine) RemoveContainer(_ context.Context, id string) error {
	e.writes++
	delete(e.containers, id)
	return nil
}
func (e *receiptEngine) RenameContainer(_ context.Context, id, name string) error {
	e.writes++
	c := e.containers[id]
	c.Name = "/" + name
	e.containers[id] = c
	return nil
}
func mdArchive(t *testing.T, c container.InspectResponse) *bundle.Archive {
	t.Helper()
	root := t.TempDir()
	raw, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "container.inspect.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return &bundle.Archive{Dir: root, Manifest: bundle.Manifest{Version: 1, Containers: []bundle.Container{{ContainerName: "demo", Image: c.Config.Image}}}}
}

func TestLostSwitchReceiptFindsCandidateWithoutRepeatingCreate(t *testing.T) {
	ctx := context.Background()
	a := mdArchive(t, basicRestoreInspect("demo"))
	e := &receiptEngine{containers: map[string]container.InspectResponse{}, images: map[string]string{"busybox:latest": "image-id"}}
	var saved []byte
	stop := errors.New("interrupted journal")
	opts := Options{NoStart: true, Record: func(_ context.Context, i Item) error {
		if i.Step == "switch" {
			var err error
			saved, err = json.Marshal(i)
			if err != nil {
				t.Fatal(err)
			}
			return stop
		}
		return nil
	}}
	p, err := Prepare(ctx, e, a, opts)
	if err != nil || e.writes != 0 {
		t.Fatalf("prepare: %v writes %d", err, e.writes)
	}
	r, err := Apply(ctx, e, p)
	if !errors.Is(err, stop) || !errors.Is(err, ErrUncertain) || r.Outcome != Unknown || e.writes != 1 {
		t.Fatalf("%+v: %v writes %d", r, err, e.writes)
	}
	var item Item
	if err := json.Unmarshal(saved, &item); err != nil {
		t.Fatal(err)
	}
	obs, err := Reconcile(ctx, e, item)
	if err != nil || !obs.Matches || !obs.Owned || obs.Name != item.CandidateName || obs.ID != "new-id" || e.writes != 1 {
		t.Fatalf("%+v %v", obs, err)
	}
	// Reuse of the temporary name/ID with a different owner must not trigger cleanup.
	c := e.containers["new-id"]
	c.Config.Labels[OwnerLabel] = "external"
	e.containers["new-id"] = c
	obs, err = Reconcile(ctx, e, item)
	if err != nil || obs.Matches || obs.Owned {
		t.Fatalf("%+v %v", obs, err)
	}
	if err := RollbackCandidate(e, item.CandidateID, item.Owner, nil); err == nil || e.writes != 1 {
		t.Fatalf("foreign was removed: %v", err)
	}
}
func TestPrepareRejectsDuplicateNamesAndConflictingImageIdentity(t *testing.T) {
	ctx := context.Background()
	c := basicRestoreInspect("demo")
	c.Image = "expected"
	a := mdArchive(t, c)
	e := &receiptEngine{images: map[string]string{"busybox:latest": "different"}, containers: map[string]container.InspectResponse{}}
	r, err := Preview(ctx, e, a, Options{})
	if err != nil || r.Containers[0].Image.Action != "conflict" || r.Containers[0].Image.CurrentID != "different" {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := Prepare(ctx, e, a, Options{}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	a.Manifest.Containers = append(a.Manifest.Containers, a.Manifest.Containers[0])
	if _, err := Prepare(ctx, e, a, Options{}); !errors.Is(err, ErrInvalidManifest) {
		t.Fatal(err)
	}
	if e.writes != 0 {
		t.Fatal("preview mutated target")
	}
}
func TestResourceReconciliationUsesIDAndFingerprint(t *testing.T) {
	ctx := context.Background()
	e := &receiptEngine{}
	e.net = network.Inspect{Network: network.Network{Name: "external", ID: "net-id", Driver: "bridge"}}
	e.vol = volume.Volume{Name: "data", Driver: "local"}
	for _, i := range []Item{{Kind: "network", Name: "external", ID: "net-id", Fingerprint: fingerprint(newRestoreNetworkFingerprint(e.net))}, {Kind: "volume", Name: "data", Fingerprint: fingerprint(newRestoreVolumeFingerprint(e.vol))}} {
		i.DaemonID = "fixture-engine"
		o, err := Reconcile(ctx, e, i)
		if err != nil || !o.Matches || o.Owned {
			t.Fatalf("%+v %v", o, err)
		}
		i.Fingerprint = "different"
		o, err = Reconcile(ctx, e, i)
		if err != nil || o.Matches {
			t.Fatalf("%+v %v", o, err)
		}
	}
	if e.writes != 0 {
		t.Fatal("reconcile mutated target")
	}
}

func (e *receiptEngine) DaemonID(context.Context) (string, error) {
	if e.daemonID == "" {
		return "fixture-engine", nil
	}
	return e.daemonID, nil
}
func TestPlanAndJournalRejectDifferentDaemonBeforeResourceLookup(t *testing.T) {
	ctx := context.Background()
	a := mdArchive(t, basicRestoreInspect("demo"))
	e := &receiptEngine{daemonID: "source", images: map[string]string{"busybox:latest": "image-id"}, containers: map[string]container.InspectResponse{}}
	p, err := Prepare(ctx, e, a, Options{NoStart: true})
	if err != nil {
		t.Fatal(err)
	}
	other := &receiptEngine{daemonID: "other"}
	if _, err := Apply(ctx, other, p); !errors.Is(err, ErrConflict) {
		t.Fatalf("Apply to another daemon: %v", err)
	}
	for _, kind := range []string{"volume", "network", "container", "image"} {
		if _, err := Reconcile(ctx, other, Item{DaemonID: "source", Kind: kind, Name: "same-name"}); !errors.Is(err, ErrConflict) {
			t.Fatalf("Reconcile(%s) on another daemon: %v", kind, err)
		}
	}
	if other.writes != 0 {
		t.Fatal("unreviewed daemon was changed")
	}
}
