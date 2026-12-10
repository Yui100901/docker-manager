package images

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/moby/moby/client"
	digest "github.com/opencontainers/go-digest"
)

func TestEngineHTTP200CanReportFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			w.Header().Set("Api-Version", "1.49")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"status":"in progress"}`)
		fmt.Fprintln(w, `{"errorDetail":{"message":"transfer rejected"}}`)
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost(srv.URL), client.WithAPIVersion("1.49"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	engine := Engine{Client: cli}
	for _, op := range []string{"load", "pull", "push"} {
		t.Run(op, func(t *testing.T) {
			var e error
			switch op {
			case "load":
				_, e = engine.Load(t.Context(), strings.NewReader("archive"), io.Discard)
			case "pull":
				_, e = engine.Pull(t.Context(), "example/image:test", "", io.Discard)
			case "push":
				_, e = engine.Push(t.Context(), "example/image:test", "", io.Discard)
			}
			if e == nil || !strings.Contains(e.Error(), "transfer rejected") {
				t.Fatalf("stream error lost: %v", e)
			}
		})
	}
}
func TestPushReceiptAcceptsDigestStatus(t *testing.T) {
	id := digest.FromString("manifest")
	v, err := ConsumeProgress(t.Context(), "push", nil, strings.NewReader(fmt.Sprintf(`{"status":"test: digest: %s size: 518"}`, id)))
	if err != nil || v.ManifestDigest != id {
		t.Fatalf("receipt: %+v %v", v, err)
	}
}
func TestCatalogTagsPaginationAndAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer scoped" {
			w.Header().Set("WWW-Authenticate", "Bearer registry")
			w.WriteHeader(401)
			return
		}
		if r.URL.Query().Get("n") != "1" {
			t.Error("missing page limit")
		}
		switch r.URL.Path {
		case "/v2/_catalog":
			if r.URL.Query().Get("last") == "" {
				w.Header().Set("Link", `</v2/_catalog?n=1&last=a>; rel="next"`)
				fmt.Fprint(w, `{"repositories":["a"]}`)
				return
			}
			fmt.Fprint(w, `{"repositories":["b"]}`)
		case "/v2/a/tags/list":
			fmt.Fprint(w, `{"name":"a","tags":["test"]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	r := Registry{BaseURL: srv.URL, Authorize: func(ctx context.Context, challenge string) (string, error) {
		if challenge != "Bearer registry" {
			t.Errorf("wrong challenge: %s", challenge)
		}
		return "Bearer scoped", nil
	}}
	page, e := r.Catalog(t.Context(), 1, "")
	if e != nil || len(page.Names) != 1 || page.Next != "a" {
		t.Fatalf("first page: %+v %v", page, e)
	}
	page, e = r.Catalog(t.Context(), 1, page.Next)
	if e != nil || page.Names[0] != "b" || page.Next != "" {
		t.Fatalf("next page: %+v %v", page, e)
	}
	page, e = r.Tags(t.Context(), "a", 1, "")
	if e != nil || len(page.Names) != 1 || page.Names[0] != "test" {
		t.Fatalf("tags: %+v %v", page, e)
	}
}

func TestTransferBatchKeepsItemAndStageResults(t *testing.T) {
	f := fixture(t, "gzip")
	regServer := httptest.NewServer(http.HandlerFunc(f.serve))
	defer regServer.Close()
	loadAttempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/_ping"):
			w.Header().Set("Api-Version", "1.49")
		case strings.HasSuffix(r.URL.Path, "/images/load"):
			_, _ = io.Copy(io.Discard, r.Body)
			loadAttempts++
			w.Header().Set("Content-Type", "application/json")
			if loadAttempts == 1 {
				fmt.Fprintln(w, `{"error":"no space left"}`)
				return
			}
			fmt.Fprintln(w, `{"stream":"Loaded image: sdk/demo:test\n"}`)
		case strings.HasSuffix(r.URL.Path, "/json"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"Id":%q}`, f.config.Digest)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost(srv.URL), client.WithAPIVersion("1.49"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Close()
	opts := ExportOptions{Platform: testPlatform, TempDir: t.TempDir()}
	item := TransferItem{Repository: "sdk/demo", Ref: "test", LocalTag: "sdk/demo:test"}
	reg := Registry{BaseURL: regServer.URL}
	results, err := reg.TransferBatch(t.Context(), []TransferItem{item, item}, Engine{cli}, opts, nil)
	if err == nil || !strings.Contains(err.Error(), "no space left") || len(results) != 2 || results[0].Stage != "load" || results[0].Err == nil || results[1].Stage != "complete" || results[1].Err != nil || results[1].Loaded.ImageID != f.config.Digest.String() {
		t.Fatalf("result %+v %v", results, err)
	}
	if entries, err := os.ReadDir(opts.TempDir); err != nil || len(entries) != 0 {
		t.Fatalf("scratch left: %v %v", entries, err)
	}
}
