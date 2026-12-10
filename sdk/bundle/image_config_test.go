package bundle

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/opencontainers/go-digest"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

func TestImageConfigProof(t *testing.T) {
	amd := []byte(`{"architecture":"amd64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	arm := []byte(`{"architecture":"arm64","os":"linux","rootfs":{"type":"layers","diff_ids":[]}}`)
	amdID, armID := digest.FromBytes(amd), digest.FromBytes(arm)
	desc := func(id digest.Digest) map[string]string { return map[string]string{"digest": id.String()} }
	marshal := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	manifest := func(id digest.Digest) []byte {
		return marshal(map[string]any{"schemaVersion": 2, "config": desc(id), "layers": []any{}})
	}
	m, m2 := manifest(amdID), manifest(armID)
	mID, m2ID := digest.FromBytes(m), digest.FromBytes(m2)
	index := marshal(map[string]any{"schemaVersion": 2, "manifests": []any{desc(mID), desc(m2ID)}})
	rootID := digest.FromBytes(index)
	write := func(t *testing.T, members map[string][]byte) string {
		t.Helper()
		filename := filepath.Join(t.TempDir(), "image.tar")
		f, err := os.Create(filename)
		if err != nil {
			t.Fatal(err)
		}
		w := tar.NewWriter(f)
		for name, data := range members {
			if err = w.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(data))}); err != nil {
				t.Fatal(err)
			}
			if _, err = w.Write(data); err != nil {
				t.Fatal(err)
			}
		}
		if err = w.Close(); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		return filename
	}
	platform := &oci.Platform{OS: "linux", Architecture: "amd64"}
	graph := func() map[string][]byte {
		return map[string][]byte{"index.json": marshal(map[string]any{"manifests": []any{desc(rootID)}}), blobName(rootID): index, blobName(mID): m, blobName(m2ID): m2, blobName(amdID): amd, blobName(armID): arm}
	}
	for _, tc := range []struct {
		name     string
		image    digest.Digest
		manifest digest.Digest
		platform *oci.Platform
		edit     func(map[string][]byte)
		want     digest.Digest
		err      string
	}{
		{name: "platform manifest", image: mID, want: amdID},
		{name: "select running platform in index", image: rootID, manifest: m2ID, want: armID},
		{name: "absent original index but present container manifest", image: digest.FromString("different index"), manifest: mID, want: amdID},
		{name: "index plus known platform", image: rootID, platform: platform, want: amdID},
		{name: "unknown platform in index", image: rootID, err: "ambiguous"},
		{name: "inconsistent source identities", image: amdID, manifest: m2ID, err: "does not prove"},
		{name: "corrupt manifest", image: mID, edit: func(files map[string][]byte) { files[blobName(mID)] = m2 }, err: "digest mismatch"},
		{name: "unreferenced config bytes", image: digest.FromString("orphan"), edit: func(files map[string][]byte) { files[blobName(digest.FromString("orphan"))] = []byte("orphan") }, err: "does not prove"},
		{name: "wrong architecture", image: m2ID, platform: platform, err: "does not prove"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := graph()
			if tc.edit != nil {
				tc.edit(files)
			}
			source := container.InspectResponse{Image: tc.image.String(), Platform: "linux"}
			if tc.manifest != "" || tc.platform != nil {
				source.ImageManifestDescriptor = &oci.Descriptor{Digest: tc.manifest, Platform: tc.platform}
			}
			id, p, err := ImageConfig(t.Context(), write(t, files), source)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("expected %s, got %v", tc.err, err)
				}
				return
			}
			if err != nil || id != tc.want || p.OS != "linux" || p.Architecture == "" {
				t.Fatalf("%s %+v: %v", id, p, err)
			}
		})
	}
	t.Run("legacy store with exact config digest and only docker manifest", func(t *testing.T) {
		file := amdID.Encoded() + ".json"
		files := map[string][]byte{"manifest.json": marshal([]map[string]any{{"Config": file, "RepoTags": []string{"some/rebound:tag"}, "Layers": []string{"old/layer.tar"}}}), file: amd, "old/layer.tar": []byte("data")}
		src := container.InspectResponse{Image: amdID.String(), Platform: "linux"}
		id, p, err := ImageConfig(t.Context(), write(t, files), src)
		if err != nil || id != amdID || p.Architecture != "amd64" {
			t.Fatalf("%s %+v %v", id, p, err)
		}
		delete(files, "old/layer.tar")
		if _, _, err := ImageConfig(t.Context(), write(t, files), src); err == nil || !strings.Contains(err.Error(), "missing archived image layer") {
			t.Fatal(err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := ImageConfig(ctx, "does-not-exist", container.InspectResponse{}); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
