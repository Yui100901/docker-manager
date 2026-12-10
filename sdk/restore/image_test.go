package restore

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/images"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/volume"
	digest "github.com/opencontainers/go-digest"
)

type portableImageEngine struct {
	*receiptEngine
	localID  string
	configs  map[string]digest.Digest
	untagged bool
}

func (e *portableImageEngine) VerifyImageConfig(_ context.Context, id string, proof ImageProof) error {
	if proof.Platform.OS != "linux" || proof.Platform.Architecture != "amd64" || e.configs[id] != proof.Config {
		return images.ErrConfigMismatch
	}
	return nil
}

func (e *portableImageEngine) LoadImageReceipt(context.Context, string, io.Writer) (images.Receipt, error) {
	e.writes++
	e.images[e.localID] = e.localID
	if !e.untagged {
		e.images["busybox:latest"] = e.localID
	}
	return images.Receipt{ImageID: e.localID}, nil
}

func portableImageArchive(t *testing.T) (*bundle.Archive, digest.Digest) {
	t.Helper()
	config := []byte(`{"os":"linux","architecture":"amd64","rootfs":{"type":"layers","diff_ids":[]}}`)
	expected := digest.FromBytes(config)
	source := basicRestoreInspect("demo")
	source.Image = expected.String()
	a := mdArchive(t, source)
	a.Manifest.Containers[0].ImageArchive = "image.tar"
	file, err := os.Create(filepath.Join(a.Dir, "image.tar"))
	if err != nil {
		t.Fatal(err)
	}
	w := tar.NewWriter(file)
	configName := expected.Encoded() + ".json"
	manifest, err := json.Marshal([]map[string]any{{"Config": configName, "RepoTags": []string{"busybox:latest"}, "Layers": []string{}}})
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"manifest.json": manifest, configName: config} {
		if err := w.WriteHeader(&tar.Header{Name: name, Size: int64(len(b)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), file.Close()); err != nil {
		t.Fatal(err)
	}
	return a, expected
}

func TestPortableImageIdentityInReviewApplyAndReconciliation(t *testing.T) {
	for _, untagged := range []bool{false, true} {
		name := "tagged"
		if untagged {
			name = "id-only"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			a, expected := portableImageArchive(t)
			localID := digest.FromString("target store manifest").String()
			e := &portableImageEngine{receiptEngine: &receiptEngine{containers: map[string]container.InspectResponse{}, images: map[string]string{}}, localID: localID, untagged: untagged, configs: map[string]digest.Digest{localID: expected}}
			plan, err := Preview(ctx, e, a, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if p := plan.Containers[0].Image; p.Action != "load-archive" || p.ImageProof == nil || p.ImageProof.Config != expected {
				t.Fatalf("preview %+v", p)
			}
			p, err := Prepare(ctx, e, a, Options{NoStart: true})
			if err != nil {
				t.Fatal(err)
			}
			r, err := Apply(ctx, e, p)
			if err != nil {
				t.Fatalf("%+v: %v", r, err)
			}
			c := e.containers["new-id"]
			if c.Config.Image != localID || c.ImageManifestDescriptor == nil || c.ImageManifestDescriptor.Platform.Architecture != "amd64" {
				t.Fatalf("candidate not bound to verified image/platform: %+v", c)
			}
			var item Item
			for _, i := range r.Items {
				if i.Kind == "image" && i.Outcome == Committed {
					item = i
				}
			}
			if item.ID != localID || item.ImageProof == nil || item.ImageProof.Config != expected {
				t.Fatal(item)
			}
			obs, err := Reconcile(ctx, e, item)
			if err != nil || !obs.Matches {
				t.Fatalf("%+v %v", obs, err)
			}
			if untagged {
				if item.ImageLookup != localID {
					t.Fatal(item.ImageLookup)
				}
				return
			}
			delete(e.containers, "new-id")
			e.images["busybox:latest"] = digest.FromString("same tag and layers but different config").String()
			e.configs[e.images["busybox:latest"]] = digest.FromString("other config")
			plan, err = Preview(ctx, e, a, Options{})
			if err != nil || plan.Containers[0].Image.Action != "conflict" {
				t.Fatalf("%+v %v", plan, err)
			}
			before := e.writes
			if _, err = Prepare(ctx, e, a, Options{}); !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
			if _, err = Apply(ctx, e, p); !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
			obs, err = Reconcile(ctx, e, item)
			if err != nil || obs.Matches || !obs.Exists || e.writes != before {
				t.Fatalf("rebound %+v %v", obs, err)
			}
		})
	}
}

func TestReconcileVolumeCreationTime(t *testing.T) {
	e := &receiptEngine{vol: volume.Volume{Name: "data", CreatedAt: "2026-01-01T01:00:00Z", Driver: "local"}}
	item := Item{DaemonID: "fixture-engine", Kind: "volume", Name: "data", VolumeCreatedAt: e.vol.CreatedAt, Fingerprint: fingerprint(newRestoreVolumeFingerprint(e.vol))}
	for _, want := range []bool{true, false, true} {
		obs, err := Reconcile(t.Context(), e, item)
		if err != nil || obs.Matches != want {
			t.Fatalf("%+v %v want %v", obs, err, want)
		}
		if want {
			e.vol.CreatedAt = "2026-01-02T01:00:00Z"
		} else {
			item.VolumeCreatedAt = ""
		}
	}
}
