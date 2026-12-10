package images

import (
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/pkg/authconfig"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/client"
)

// The fixture is intentionally restricted to a disposable registry and engine.
func TestRegistryArchiveIsolatedEngine(t *testing.T) {
	registryURL := os.Getenv("DM_TEST_IMAGE_REGISTRY")
	if registryURL == "" {
		t.Skip("set DM_TEST_IMAGE_REGISTRY to a disposable test Registry")
	}
	daemon := os.Getenv("DM_TEST_IMAGE_ENGINE")
	if daemon == "" {
		t.Fatal("set DM_TEST_IMAGE_ENGINE to a disposable Docker daemon")
	}
	host := strings.TrimPrefix(strings.TrimPrefix(registryURL, "http://"), "https://")
	if daemonRegistry := os.Getenv("DM_TEST_IMAGE_PUSH_HOST"); daemonRegistry != "" {
		host = daemonRegistry
	}
	user, pass := os.Getenv("DM_TEST_IMAGE_USER"), os.Getenv("DM_TEST_IMAGE_PASSWORD")
	reg := Registry{BaseURL: registryURL, HTTP: &http.Client{Timeout: 15 * time.Second, Transport: registryFixtureTrace{t}}}
	auth := ""
	if user != "" {
		reg.Authorization = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
		var err error
		auth, err = authconfig.Encode(registry.AuthConfig{Username: user, Password: pass, ServerAddress: host})
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	// Export succeeds before any Engine client exists.
	archive, err := os.CreateTemp(t.TempDir(), "offline-*.tar")
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	opts := ExportOptions{Platform: testPlatform, TempDir: t.TempDir()}
	target := host + "/sdk/restored:test"
	export, err := reg.Export(ctx, "sdk/source", "test", target, archive, opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(export.Layers) == 0 || len(export.DiffIDs) == 0 || export.ExpandedBytes == 0 {
		t.Fatalf("no verified layers: %+v", export)
	}
	if _, err = archive.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	cli, err := client.New(client.WithHost(daemon))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	engine := Engine{Client: cli}
	if _, err = engine.Load(ctx, archive, io.Discard); err != nil {
		t.Fatal(err)
	}
	tree, err := engine.Tree(ctx, target, 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.VerifyLoaded(ctx, "sha256:"+tree.ID, export.ImageID, opts); err != nil {
		t.Fatal(err)
	}
	if tree.Platform != "linux/amd64" || len(tree.RootFSLayers) != len(export.DiffIDs) || len(tree.History) == 0 || tree.HistorySize == 0 || tree.Size == 0 {
		t.Fatalf("tree differs from verified archive: %+v %+v", tree, export)
	}
	for i, v := range export.DiffIDs {
		if tree.RootFSLayers[i] != v.String() {
			t.Fatalf("layer %d differs: %s %s", i, tree.RootFSLayers[i], v)
		}
	}
	pushed, err := engine.Push(ctx, target, auth, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	m, id, err := reg.Manifest(ctx, "sdk/restored", "test", testPlatform)
	if err != nil {
		t.Fatal(err)
	}
	if m.Config.Digest != export.ImageID || pushed.ManifestDigest != id {
		t.Fatalf("push receipt differs from target registry: %v %v %v", pushed, id, m.Config.Digest)
	}
	t.Logf("platform=%s source=%s config=%s layers=%d bytes=%d history=%d pushed=%s", tree.Platform, export.ManifestDigest, export.ImageID, len(export.Layers), tree.Size, len(tree.History), id)
}

type registryFixtureTrace struct{ t *testing.T }

func (tr registryFixtureTrace) RoundTrip(req *http.Request) (*http.Response, error) {
	tr.t.Logf("registry request %s %s", req.Method, req.URL.Path)
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		tr.t.Logf("registry response %d %s bytes=%d", resp.StatusCode, req.URL.Path, resp.ContentLength)
	}
	return resp, err
}
