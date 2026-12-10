package bundle

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
)

func captureImageArchive(t *testing.T, wrong bool) (string, []byte) {
	t.Helper()
	config := []byte(`{"architecture":"amd64","os":"linux"}`)
	digest := fmt.Sprintf("%x", sha256.Sum256(config))
	name := "blobs/sha256/" + digest
	if wrong {
		config = []byte("other contents")
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	manifest, err := json.Marshal([]map[string]any{{"Config": name, "Layers": []string{"layer.tar"}, "RepoTags": []string{"fixture/app:1"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		name string
		b    []byte
	}{{name, config}, {"manifest.json", manifest}, {"layer.tar", []byte("layer")}} {
		if err = tw.WriteHeader(&tar.Header{Name: file.name, Mode: 0600, Size: int64(len(file.b))}); err != nil {
			t.Fatal(err)
		}
		if _, err = tw.Write(file.b); err != nil {
			t.Fatal(err)
		}
	}
	if err = tw.Close(); err != nil {
		t.Fatal(err)
	}
	return "sha256:" + digest, buf.Bytes()
}

func TestCaptureFromExplicitEngine(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		omit, duplicate, drift, wrongArchive bool
		limit                                int64
		want                                 string
	}{
		{name: "merged with images"}, {name: "metadata only", omit: true}, {name: "two aliases", duplicate: true, want: "duplicate"}, {name: "source changed", drift: true, want: "changed"}, {name: "incorrect saved config", wrongArchive: true, want: "digest"}, {name: "byte limit", limit: 1, want: "budget"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, archive := captureImageArchive(t, tc.wrongArchive)
			var exports, inspects atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/_ping" {
					w.Header().Set("API-Version", "1.49")
					return
				}
				p := strings.TrimPrefix(r.URL.Path, "/v1.49")
				w.Header().Set("Content-Type", "application/json")
				switch {
				case p == "/containers/web/json" || p == "/containers/api/json" || p == "/containers/alias/json":
					name := strings.Split(p, "/")[2]
					if name == "alias" {
						name = "web"
					}
					cid := name + "-id"
					if inspects.Add(1) > 2 && tc.drift {
						cid = "replacement"
					}
					err := json.NewEncoder(w).Encode(map[string]any{
						"Id": cid, "Name": "/" + name, "Image": id, "Platform": "linux", "Config": map[string]any{"Image": "fixture/app:1"}, "HostConfig": map[string]any{},
						"NetworkSettings": map[string]any{"Networks": map[string]any{"bridge": map[string]any{}, "team": map[string]any{"NetworkID": "team-id"}}},
						"Mounts":          []map[string]any{{"Type": "volume", "Name": "data", "Destination": "/data"}},
					})
					if err != nil {
						t.Error(err)
					}
				case p == "/networks/team":
					fmt.Fprint(w, `{"Id":"team-id","Name":"team","Driver":"bridge"}`)
				case p == "/volumes/data":
					fmt.Fprint(w, `{"Name":"data","Driver":"local"}`)
				case p == "/images/fixture/app:1/json":
					json.NewEncoder(w).Encode(map[string]any{"Id": id})
				case p == "/images/get":
					exports.Add(1)
					w.Header().Set("Content-Type", "application/x-tar")
					w.Write(archive)
				default:
					t.Errorf("unexpected API %s", r.URL)
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			client, err := moby.New(moby.WithHost(srv.URL), moby.WithAPIVersion("1.49"))
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			refs := []string{"web", "api"}
			if tc.duplicate {
				refs[1] = "alias"
			}
			stage := t.TempDir()
			target := filepath.Join(t.TempDir(), "backup.tar.gz")
			entry, err := Capture(t.Context(), client, refs, target, CaptureOptions{OmitImages: tc.omit, MaxBytes: tc.limit, StagingDir: stage})
			roots, statErr := os.ReadDir(stage)
			if statErr != nil || len(roots) != 0 {
				t.Fatalf("staging survived capture: %v %v", roots, statErr)
			}
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("expected %s: %v", tc.want, err)
				}
				if _, e := os.Stat(target); !os.IsNotExist(e) {
					t.Fatal("partially published archive")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			a, err := Open(t.Context(), entry, OpenOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			if len(a.Manifest.Containers) != 2 || !a.VerifiedChecksum {
				t.Fatal(a.Manifest)
			}
			if tc.omit && exports.Load() != 0 || !tc.omit && exports.Load() != 2 {
				t.Fatal("incorrect image export count")
			}
			for _, c := range a.Manifest.Containers {
				if c.Path == "" || len(c.Networks) != 1 || c.Networks[0].Name != "team" || len(c.Volumes) != 1 || c.Volumes[0].Name != "data" || tc.omit != (c.ImageArchive == "") {
					t.Fatal(c)
				}
				dir, e := EntryDir(a.Dir, c)
				if e != nil {
					t.Fatal(e)
				}
				v, e := ReadContainer(dir, c)
				if e != nil || v.ID != c.ContainerName+"-id" {
					t.Fatalf("inspect mismatch: %v", e)
				}
				compose, e := os.ReadFile(filepath.Join(dir, c.ComposeFile))
				if e != nil || !bytes.Contains(compose, []byte("services:")) {
					t.Fatalf("compose mismatch: %v", e)
				}
			}
		})
	}
}

func TestCaptureValidatesContainerdImageIndexIdentity(t *testing.T) {
	config := []byte(`{"architecture":"amd64","os":"linux"}`)
	cfg := fmt.Sprintf("%x", sha256.Sum256(config))
	marshal := func(v any) []byte {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	manifest := marshal(map[string]any{"schemaVersion": 2, "config": map[string]string{"digest": "sha256:" + cfg}})
	child := fmt.Sprintf("%x", sha256.Sum256(manifest))
	index := marshal(map[string]any{"schemaVersion": 2, "manifests": []map[string]string{{"digest": "sha256:" + child}}})
	parent := fmt.Sprintf("%x", sha256.Sum256(index))
	refs := marshal(map[string]any{"manifests": []map[string]string{{"digest": "sha256:" + parent}}})
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for name, data := range map[string][]byte{"index.json": refs, "blobs/sha256/" + cfg: config, "blobs/sha256/" + child: manifest, "blobs/sha256/" + parent: index} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Size: int64(len(data)), Mode: 0600}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "image.tar")
	if err := os.WriteFile(filename, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{parent, child} {
		if _, _, err := ImageConfig(t.Context(), filename, container.InspectResponse{Image: "sha256:" + id}); err != nil {
			t.Fatal(err)
		}
	}
	bad, damaged := captureImageArchive(t, true)
	if err := os.WriteFile(filename, damaged, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ImageConfig(t.Context(), filename, container.InspectResponse{Image: bad}); err == nil {
		t.Fatal("mismatched config digest accepted")
	}
}
