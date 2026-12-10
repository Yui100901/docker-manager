package prune_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/prune"
	moby "github.com/moby/moby/client"
)

func TestPreviewBindingRejectsEditedOrTransferredPlansBeforeIO(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/system/df"):
			io.WriteString(w, `{"ContainerUsage":{"Items":[{"Id":"original","State":"exited"}]},"VolumeUsage":{"Items":[{"Name":"vol","Driver":"local","Labels":{"generation":"one"},"UsageData":{"RefCount":0,"Size":10}}]}}`)
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/containers/json"):
			io.WriteString(w, "[]")
		default:
			t.Errorf("unexpected Engine request: %s %s", r.Method, r.URL)
			http.Error(w, "unexpected request", 400)
		}
	}))
	defer server.Close()
	newClient := func() prune.Client {
		t.Helper()
		c, err := moby.New(moby.WithHost(server.URL), moby.WithAPIVersion("1.52"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return prune.NewClient(c)
	}
	source, other := newClient(), newClient()
	for _, name := range []string{"JSON round trip", "different client", "modified ID", "modified volume fingerprint", "edited selection", "reselect edited candidate"} {
		t.Run(name, func(t *testing.T) {
			plan, err := prune.Preview(t.Context(), source, server.URL, prune.FilterOptions{Only: []string{"container", "volume"}})
			if err != nil || len(plan.StoppedContainers) != 1 || len(plan.UnusedVolumes) != 1 {
				t.Fatalf("preview: %+v %v", plan, err)
			}
			before := requests.Load()
			target := source
			switch name {
			case "JSON round trip":
				encoded, e := json.Marshal(plan)
				if e != nil {
					t.Fatal(e)
				}
				var copied prune.Plan
				if e = json.Unmarshal(encoded, &copied); e != nil {
					t.Fatal(e)
				}
				plan = copied
			case "different client":
				target = other
			case "modified ID":
				plan.StoppedContainers[0].ID = "different"
			case "modified volume fingerprint":
				plan.UnusedVolumes[0].Snapshot.Labels["generation"] = "two"
			case "edited selection":
				plan, err = plan.Select([]prune.Key{{Kind: "container", ID: "original"}})
				if err != nil {
					t.Fatal(err)
				}
				plan.StoppedContainers[0].ID = "different"
			case "reselect edited candidate":
				plan.StoppedContainers[0].ID = "different"
				_, err = plan.Select([]prune.Key{{Kind: "container", ID: "different"}})
			}
			if name != "reselect edited candidate" {
				_, err = prune.Apply(t.Context(), target, plan, prune.ApplyOptions{AllowNonAtomic: true})
			}
			if !errors.Is(err, prune.ErrRefused) || requests.Load() != before {
				t.Fatalf("expected refusal before I/O: %v calls before=%d after=%d", err, before, requests.Load())
			}
		})
	}
}
