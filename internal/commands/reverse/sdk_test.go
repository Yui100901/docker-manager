package reverse

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"docker-manager/internal/docker"
	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"github.com/moby/moby/api/types/container"
	"go.yaml.in/yaml/v3"
)

// The independent CLI and SDK read the same daemon fixture; this also exercises
// the real Cobra argument path and Moby HTTP adapter without requiring a daemon.
func TestReverseCLIAndSDKShareInspectSemantics(t *testing.T) {
	raw, err := os.ReadFile("../../../sdk/runconfig/testdata/inspect.json")
	if err != nil {
		t.Fatal(err)
	}
	var info container.InspectResponse
	if err = json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/v1.55")
		switch path {
		case "/_ping":
			w.Header().Set("API-Version", "1.55")
			_, _ = w.Write([]byte("OK"))
		case "/containers/json":
			_, _ = w.Write([]byte(`[{"Id":"fixture-container-id","Names":["/checkout"],"State":"running"}]`))
		case "/containers/checkout/json":
			_, _ = w.Write(raw)
		case "/networks/front-net", "/networks/back-net", "/volumes/shared":
			_, _ = w.Write([]byte("{}"))
		default:
			t.Errorf("unexpected Docker API request %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer fixture.Close()
	old := docker.CurrentOptions()
	oldManager := containerManager
	defer func() { docker.Configure(old); SetContainerManager(oldManager) }()
	disabled := false
	docker.Configure(docker.Options{Host: "tcp://" + strings.TrimPrefix(fixture.URL, "http://"), HostSet: true, APIVersion: "1.55", APIVersionSet: true, TLSVerify: &disabled, CertPathSet: true})
	SetContainerManager(nil)
	cmd := NewReverseCommand()
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	cmd.SetArgs([]string{"checkout", "--reverse-type", "compose", "--redact-profile", "strict", "--preserve-volumes"})
	if err = cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var doc ComposeFile
	if err = yaml.Unmarshal(output.Bytes(), &doc); err != nil {
		t.Fatalf("invalid compose: %v\\n%s", err, output.String())
	}
	golden, err := runconfig.Normalize(context.Background(), info, runconfig.Options{PreserveVolumes: true, FilterDefaultEnvs: true, MergePorts: true, RedactProfile: "strict"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(golden.Compose, doc.Services["checkout"]) {
		t.Fatalf("CLI: %+v\\nSDK: %+v", doc.Services["checkout"], golden.Compose)
	}
}
