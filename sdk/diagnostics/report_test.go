package diagnostics_test

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/diagnostics"
	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/moby/moby/api/types/registry"
)

func TestCollectKeepsPartialEvidenceAndRedactsReports(t *testing.T) {
	const secret = "unique-fixture-password"
	for _, tc := range []struct {
		name         string
		cut, denied  bool
		status, logs string
		matches      uint64
	}{
		{"normal", false, false, "ok", "", 1}, {"denied", false, true, "partial", "", 1}, {"half log frame", true, false, "partial", "truncated-stream", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := make(chan string, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/_ping" {
					w.Header().Set("API-Version", "1.49")
					fmt.Fprint(w, "OK")
					return
				}
				path := strings.TrimPrefix(r.URL.Path, "/v1.49")
				w.Header().Set("Content-Type", "application/json")
				switch path {
				case "/version":
					fmt.Fprint(w, "{}")
				case "/containers/json":
					fmt.Fprint(w, `[{"Id":"ok","Names":["/web"]},{"Id":"restricted","Names":["/same"]}]`)
				case "/containers/ok/json":
					fmt.Fprintf(w, `{"Id":"ok","Config":{"Env":["SECRET=%s"]},"State":{"Status":"running","Health":{"Status":"unhealthy","FailingStreak":3}},"RestartCount":4,"HostConfig":{"LogConfig":{"Type":"json-file"}},"Mounts":[{"Type":"volume","Name":"store"}]}`, secret)
				case "/containers/restricted/json":
					if tc.denied {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprintf(w, `{"message":"%s"}`, secret)
					} else {
						fmt.Fprint(w, `{"Id":"restricted","Config":{},"State":{"Status":"running"}}`)
					}
				case "/containers/ok/logs":
					text := "warning " + secret + "\n"
					frame := make([]byte, 8)
					frame[0] = 1
					binary.BigEndian.PutUint32(frame[4:], uint32(len(text)))
					w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
					w.Write(frame)
					if tc.cut {
						text = text[:1]
					}
					fmt.Fprint(w, text)
				case "/containers/restricted/logs":
					w.Header().Set("Content-Type", "application/vnd.docker.raw-stream")
				case "/images/json", "/networks":
					fmt.Fprint(w, "[]")
				case "/volumes":
					fmt.Fprint(w, `{"Volumes":[{"Name":"store"}]}`)
				case "/auth":
					var cred struct{ Password string }
					if err := json.NewDecoder(r.Body).Decode(&cred); err != nil || cred.Password != secret {
						t.Errorf("missing credentials for explicit registry check")
					}
					fmt.Fprintf(w, `{"Status":"Login Succeeded","IdentityToken":"%s"}`, secret)
				default:
					writes <- path
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			client, err := engine.New(engine.Options{Host: "tcp://" + server.Listener.Addr().String()})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			result, err := diagnostics.Collect(t.Context(), client, diagnostics.Options{Location: "east", FailOn: "error", LogKeywords: []string{"warning"}, Registry: &registry.AuthConfig{ServerAddress: "registry.local", Password: secret}, RestartThreshold: 3, Thresholds: []string{"restart_warnings=0"}})
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != tc.status || result.Evaluation.GateError() == nil || result.Evaluation.Metrics["unhealthy"] != 1 || result.Evaluation.Metrics["restart_warnings"] != 1 || result.Evaluation.Metrics["log_matches"] != tc.matches {
				t.Fatalf("report %+v evaluation %+v", result, result.Evaluation)
			}
			if len(result.Volumes) != 1 || result.Volumes[0].Status != "used" || result.Volumes[0].Bytes != nil {
				t.Fatalf("volumes=%+v", result.Volumes)
			}
			foundLog, foundDenied := false, false
			for _, check := range result.Checks {
				if check.Kind == "logs" && check.ResourceID == "ok" && check.Failure == tc.logs {
					foundLog = true
				}
				if check.Kind == "inspect" && check.ResourceID == "restricted" && check.Failure == "denied" {
					foundDenied = true
				}
			}
			if !foundLog || foundDenied != tc.denied {
				t.Fatal(result.Checks)
			}
			b, err := json.Marshal(result)
			if err != nil || strings.Contains(string(b), secret) {
				t.Fatal("report leaked sensitive contents or failed to encode")
			}
			select {
			case other := <-writes:
				t.Fatalf("unexpected API operation: %s", other)
			default:
			}
		})
	}
}

func TestUnreachableDiagnosticLocation(t *testing.T) {
	client, err := engine.New(engine.Options{Host: "tcp://unused:2375", DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, fmt.Errorf("private diagnostic text")
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result, err := diagnostics.Collect(ctx, client, diagnostics.Options{Location: "west"})
	if err != nil || result.Status != "unavailable" || result.Evaluation.Metrics["missing_evidence"] != 6 {
		t.Fatalf("unexpected result %+v, %v", result, err)
	}
	for _, c := range result.Checks {
		if c.Failure != "unavailable" {
			t.Fatalf("%+v", c)
		}
	}
}
