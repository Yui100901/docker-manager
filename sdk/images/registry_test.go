package images

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/klauspost/compress/zstd"
	digest "github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

var testPlatform = oci.Platform{OS: "linux", Architecture: "amd64"}

type registryFixture struct {
	files                   map[string][]byte
	layer, config, manifest oci.Descriptor
	expanded                []byte
}

func jsonBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func describe(b []byte, media string) oci.Descriptor {
	return oci.Descriptor{Digest: digest.FromBytes(b), Size: int64(len(b)), MediaType: media}
}
func fixture(t *testing.T, format string) registryFixture {
	t.Helper()
	var raw, blob bytes.Buffer
	tw := tar.NewWriter(&raw)
	body := []byte("SDK offline roundtrip\n")
	if err := tw.WriteHeader(&tar.Header{Name: "hello.txt", Size: int64(len(body)), Mode: 0644}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var compressed io.WriteCloser
	media := oci.MediaTypeImageLayer
	switch format {
	case "gzip":
		compressed = gzip.NewWriter(&blob)
		media = oci.MediaTypeImageLayerGzip
	case "zstd":
		var err error
		compressed, err = zstd.NewWriter(&blob)
		if err != nil {
			t.Fatal(err)
		}
		media = oci.MediaTypeImageLayerZstd
	case "plain":
		blob.Write(raw.Bytes())
	default:
		t.Fatalf("unexpected format %s", format)
	}
	if compressed != nil {
		if _, err := compressed.Write(raw.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := compressed.Close(); err != nil {
			t.Fatal(err)
		}
	}
	layer := describe(blob.Bytes(), media)
	config := jsonBytes(t, oci.Image{Platform: testPlatform, RootFS: oci.RootFS{Type: "layers", DiffIDs: []digest.Digest{digest.FromBytes(raw.Bytes())}}, History: []oci.History{{CreatedBy: "COPY hello.txt /"}}})
	cfg := describe(config, oci.MediaTypeImageConfig)
	m := jsonBytes(t, oci.Manifest{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: oci.MediaTypeImageManifest, Config: cfg, Layers: []oci.Descriptor{layer}})
	selected := describe(m, oci.MediaTypeImageManifest)
	selected.Platform = &testPlatform
	wrong := selected
	wrong.Platform = &oci.Platform{OS: "linux", Architecture: "arm64"}
	wrong.Digest = digest.FromString("different")
	index := jsonBytes(t, oci.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: oci.MediaTypeImageIndex, Manifests: []oci.Descriptor{wrong, selected}})
	return registryFixture{map[string][]byte{"manifests/test": index, "manifests/" + selected.Digest.String(): m, "blobs/" + cfg.Digest.String(): config, "blobs/" + layer.Digest.String(): blob.Bytes()}, layer, cfg, selected, raw.Bytes()}
}
func (f registryFixture) serve(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.URL.Path, "/v2/sdk/demo/")
	data, ok := f.files[key]
	if !ok {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("Docker-Content-Digest", digest.FromBytes(data).String())
	w.Write(data)
}
func readArchive(t *testing.T, b []byte) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	r := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		v, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = v
	}
	return out
}
func TestExportPlatformsCompressionAndResume(t *testing.T) {
	for _, format := range []string{"gzip", "zstd", "plain"} {
		t.Run(format, func(t *testing.T) {
			f := fixture(t, format)
			var manifests, layers atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer fixture" {
					w.WriteHeader(401)
					return
				}
				if r.URL.Path == "/v2/sdk/demo/manifests/test" && manifests.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(429)
					return
				}
				if strings.HasSuffix(r.URL.Path, f.layer.Digest.String()) {
					data := f.files["blobs/"+f.layer.Digest.String()]
					split := len(data) / 2
					if layers.Add(1) == 1 {
						w.Header().Set("Content-Length", strconv.Itoa(len(data)))
						w.Write(data[:split])
						return
					}
					if r.Header.Get("Range") != fmt.Sprintf("bytes=%d-", split) {
						t.Errorf("wrong resume: %s", r.Header.Get("Range"))
						w.WriteHeader(416)
						return
					}
					w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", split, len(data)-1, len(data)))
					w.WriteHeader(206)
					w.Write(data[split:])
					return
				}
				f.serve(w, r)
			}))
			defer srv.Close()
			var out bytes.Buffer
			var events []Progress
			opts := ExportOptions{Platform: testPlatform, TempDir: t.TempDir(), Progress: func(p Progress) { events = append(events, p) }}
			got, err := (Registry{BaseURL: srv.URL, HTTP: srv.Client(), Authorization: "Bearer fixture"}).Export(t.Context(), "sdk/demo", "test", "offline/demo:test", &out, opts)
			if err != nil {
				t.Fatal(err)
			}
			if layers.Load() != 2 || manifests.Load() != 2 || len(events) < 3 || got.ImageID != f.config.Digest || got.ManifestDigest != f.manifest.Digest || got.DiffIDs[0] != digest.FromBytes(f.expanded) {
				t.Fatalf("result: %#v events %#v", got, events)
			}
			files := readArchive(t, out.Bytes())
			var m []ArchiveManifest
			if err := json.Unmarshal(files["manifest.json"], &m); err != nil {
				t.Fatal(err)
			}
			if len(m) != 1 || m[0].RepoTags[0] != "offline/demo:test" || digest.FromBytes(files[m[0].Config]) != got.ImageID || !bytes.Equal(files[m[0].Layers[0]], f.expanded) {
				t.Fatalf("archive: %+v", m)
			}
			if entries, err := os.ReadDir(opts.TempDir); err != nil || len(entries) > 0 {
				t.Fatalf("scratch: %v %v", entries, err)
			}
		})
	}
}
func TestExportFailuresAndBatch(t *testing.T) {
	f := fixture(t, "gzip")
	for _, tc := range []struct {
		name    string
		status  int
		corrupt bool
		opts    ExportOptions
		want    string
	}{
		{"auth", 401, false, ExportOptions{}, "401"},
		{"layer digest", 0, true, ExportOptions{}, "digest mismatch"},
		{"compressed limit", 0, false, ExportOptions{MaxDownload: 2}, "compressed download limit"},
		{"expanded limit", 0, false, ExportOptions{MaxExpanded: 3}, "expanded layer limit"},
		{"metadata limit", 0, false, ExportOptions{MaxMetadata: 1}, "registry metadata"},
		{"platform", 0, false, ExportOptions{Platform: oci.Platform{OS: "windows", Architecture: "amd64"}}, "windows/amd64"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.status > 0 {
					w.WriteHeader(tc.status)
					return
				}
				if tc.corrupt && strings.HasSuffix(r.URL.Path, f.layer.Digest.String()) {
					w.Write(bytes.Repeat([]byte{'x'}, int(f.layer.Size)))
					return
				}
				f.serve(w, r)
			}))
			defer srv.Close()
			o := tc.opts
			if o.Platform.OS == "" {
				o.Platform = testPlatform
			}
			o.TempDir = t.TempDir()
			_, err := (Registry{BaseURL: srv.URL}).Export(t.Context(), "sdk/demo", "test", "restore:test", io.Discard, o)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tc.want) {
				t.Fatalf("want %s, got %v", tc.want, err)
			}
			if entries, _ := os.ReadDir(o.TempDir); len(entries) > 0 {
				t.Fatalf("leaked scratch: %v", entries)
			}
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	defer srv.Close()
	reg := Registry{BaseURL: srv.URL}
	got, err := reg.ExportBatch(t.Context(), []ExportItem{{"sdk/demo", "missing", "demo:missing", io.Discard}, {"sdk/demo", "test", "demo:test", io.Discard}}, ExportOptions{Platform: testPlatform, TempDir: t.TempDir()})
	if err == nil || len(got) != 2 || got[0].Err == nil || got[1].Err != nil || got[1].Result.ImageID != f.config.Digest {
		t.Fatalf("batch %#v %v", got, err)
	}
}
func TestNoRegistryCredentialAtBlobRedirect(t *testing.T) {
	f := fixture(t, "plain")
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("credential crossed registry origin")
		}
		w.Write(f.expanded)
	}))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing registry credential")
		}
		if strings.HasSuffix(r.URL.Path, f.layer.Digest.String()) {
			http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
			return
		}
		f.serve(w, r)
	}))
	defer source.Close()
	_, err := (Registry{BaseURL: source.URL, Authorization: "Bearer local"}).Export(t.Context(), "sdk/demo", "test", "demo:test", io.Discard, ExportOptions{Platform: testPlatform})
	if err != nil {
		t.Fatal(err)
	}
}
func TestExportCanceledDuringLayer(t *testing.T) {
	f := fixture(t, "plain")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, f.layer.Digest.String()) {
			cancel()
			<-r.Context().Done()
			return
		}
		f.serve(w, r)
	}))
	defer srv.Close()
	dir := t.TempDir()
	_, err := (Registry{BaseURL: srv.URL}).Export(ctx, "sdk/demo", "test", "demo:test", io.Discard, ExportOptions{Platform: testPlatform, TempDir: dir})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) > 0 {
		t.Fatalf("leaked scratch: %v", entries)
	}
}

func TestManifestHonorsSinglePlatformAndIndexIdentity(t *testing.T) {
	f := fixture(t, "plain")
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	defer srv.Close()
	reg := Registry{BaseURL: srv.URL}
	manifest, refID, err := reg.Manifest(t.Context(), "sdk/demo", "test", testPlatform)
	if err != nil || refID != digest.FromBytes(f.files["manifests/test"]) || refID == f.manifest.Digest || manifest.Config.Digest != f.config.Digest {
		t.Fatalf("index identity: %+v %s %v", manifest, refID, err)
	}
	_, _, err = reg.Manifest(t.Context(), "sdk/demo", f.manifest.Digest.String(), oci.Platform{OS: "linux", Architecture: "arm64"})
	if err == nil {
		t.Fatal("single manifest accepted with wrong architecture")
	}
}
func TestDownloadShortRangesAndInvalidRanges(t *testing.T) {
	data := []byte("abcdefghij")
	d := describe(data, oci.MediaTypeImageLayer)
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalid_%v", invalid), func(t *testing.T) {
			out, e := os.CreateTemp(t.TempDir(), "prefix-*")
			if e != nil {
				t.Fatal(e)
			}
			defer out.Close()
			if _, e = out.Write(data[:2]); e != nil {
				t.Fatal(e)
			}
			calls := 0
			open := func(ctx context.Context, offset int64) (*http.Response, error) {
				calls++
				end := min(offset+2, int64(len(data)))
				header := make(http.Header)
				start := offset
				if invalid {
					start--
				}
				header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, len(data)))
				return &http.Response{StatusCode: 206, Header: header, ContentLength: end - offset, Body: io.NopCloser(bytes.NewReader(data[offset:end]))}, nil
			}
			err := DownloadBlob(t.Context(), d, out, open, nil)
			if invalid {
				if err == nil || calls != 1 {
					t.Fatalf("invalid range %d %v", calls, err)
				}
				return
			}
			recovered, e := io.ReadAll(out)
			if err != nil || e != nil || calls != 4 || !bytes.Equal(recovered, data) {
				t.Fatalf("resumed=%s calls=%d err=%v %v", recovered, calls, err, e)
			}
		})
	}
}
func TestRedirectedChallengeNeverReachesCredentialProvider(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("WWW-Authenticate", "Bearer downstream")
		w.WriteHeader(401)
	}))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	r := Registry{BaseURL: origin.URL, Authorize: func(context.Context, string) (string, error) { t.Error("unexpected foreign challenge"); return "", nil }}
	_, err := r.Catalog(t.Context(), 1, "")
	var status *StatusError
	if !errors.As(err, &status) || status.Status != 401 {
		t.Fatalf("foreign challenge: %v", err)
	}
}

func TestContainerdArchiveConfigIdentity(t *testing.T) {
	data := []byte(`{"architecture":"amd64"}`)
	id := digest.FromBytes(data)
	name := "blobs/sha256/" + id.Encoded()
	for _, tc := range []struct {
		name, path string
		config     []byte
		wantErr    bool
	}{
		{"matching", name, data, false}, {"wrong reference", "blobs/sha256/other", data, true}, {"different bytes", name, []byte(`{}`), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			w := tar.NewWriter(&b)
			m := jsonBytes(t, []ArchiveManifest{{Config: tc.path}})
			for key, value := range map[string][]byte{name: tc.config, "manifest.json": m} {
				if err := writeTarFile(t.Context(), w, key, int64(len(value)), bytes.NewReader(value)); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			o := ExportOptions{Platform: testPlatform}
			if err := o.limits(); err != nil {
				t.Fatal(err)
			}
			if err := verifySavedConfig(t.Context(), &b, id, o); (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
