package prune_test

import (
	"context"
	"errors"
	"github.com/Yui100901/docker-manager/sdk/prune"
	"github.com/moby/moby/api/types/container"
	moby "github.com/moby/moby/client"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type fixture struct {
	prune.Client
	requests []string
}

func (f *fixture) DiskUsage(context.Context, moby.DiskUsageOptions) (prune.DiskUsage, error) {
	var usage prune.DiskUsage
	for _, kind := range []string{"ok", "protected", "lost", "ignored"} {
		usage.Containers = append(usage.Containers, &container.Summary{ID: kind, State: "exited"})
	}
	usage.Containers = append(usage.Containers, &container.Summary{ID: "paused", State: "paused"})
	return usage, nil
}
func (f *fixture) RemoveContainer(_ context.Context, id string) error {
	f.requests = append(f.requests, id)
	if id == "lost" {
		return errors.New("transport closed")
	}
	return nil
}
func (f *fixture) InspectContainer(context.Context, string) (container.InspectResponse, error) {
	return container.InspectResponse{}, errors.New("engine unavailable")
}
func TestExplicitSelectionAndPartialResults(t *testing.T) {
	f := new(fixture)
	p, err := prune.Preview(t.Context(), f, "fixture", prune.FilterOptions{Only: []string{"container"}})
	if err != nil || len(p.StoppedContainers) != 4 || len(f.requests) != 0 {
		t.Fatalf("preview: %+v %v", p, err)
	}
	if _, err = p.Select([]prune.Key{{Kind: "container", ID: "absent"}}); err == nil {
		t.Fatal("accepted missing ID")
	}
	selected, err := p.Select([]prune.Key{{Kind: "container", ID: "ok"}, {Kind: "container", ID: "lost"}, {Kind: "container", ID: "protected"}})
	if err != nil {
		t.Fatal(err)
	}
	result, err := prune.Apply(t.Context(), f, selected, prune.ApplyOptions{Protected: func(_ context.Context, k prune.Key) (string, error) {
		if k.ID == "protected" {
			return "deployment owner", nil
		}
		return "", nil
	}})
	if err == nil || !reflect.DeepEqual(result.ContainersDeleted, []string{"ok"}) || len(result.Failures) != 1 || !result.Failures[0].Refused || len(result.UnknownOutcomes) != 1 || result.UnknownOutcomes[0].ID != "lost" || len(f.requests) != 2 {
		t.Fatalf("apply: %+v %v; calls %v", result, err, f.requests)
	}
	if _, err = prune.Apply(t.Context(), f, prune.Plan{DanglingImages: []prune.Image{{ID: "image"}}}, prune.ApplyOptions{}); err == nil {
		t.Fatal("missing acknowledgement accepted")
	}
}

func TestEngineRequestsResourceIdentitiesFromAPI152(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1.52/system/df" || r.URL.Query().Get("verbose") != "1" {
			t.Errorf("unexpected request %s", r.URL)
			http.Error(w, "verbose required", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ContainerUsage":{"Items":[{"Id":"old","State":"exited"}]}}`)
	}))
	defer server.Close()
	c, err := moby.New(moby.WithHost("tcp://"+strings.TrimPrefix(server.URL, "http://")), moby.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	plan, err := prune.Preview(t.Context(), prune.NewClient(c), "test", prune.FilterOptions{Only: []string{"container"}})
	if err != nil || len(plan.StoppedContainers) != 1 || plan.StoppedContainers[0].ID != "old" {
		t.Fatalf("plan %+v, err %v", plan, err)
	}
}
