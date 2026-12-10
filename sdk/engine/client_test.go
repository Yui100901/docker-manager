package engine_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/engine"
	moby "github.com/moby/moby/client"
)

func clientCertificate(t *testing.T, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestInventoryEndpointsIsolateNegotiationDialAndClientCredentials(t *testing.T) {
	clients := map[string]*moby.Client{}
	var wg sync.WaitGroup
	for _, name := range []string{"east", "west"} {
		var negotiations atomic.Int32
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if len(r.TLS.PeerCertificates) == 0 || r.TLS.PeerCertificates[0].Subject.CommonName != name {
				http.Error(w, "wrong identity", http.StatusForbidden)
				return
			}
			if r.URL.Path == "/_ping" {
				negotiations.Add(1)
				w.Header().Set("API-Version", "1.49")
				fmt.Fprint(w, "OK")
				return
			}
			if !strings.HasPrefix(r.URL.Path, "/v1.49/") {
				t.Errorf("unnegotiated request %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch strings.TrimPrefix(r.URL.Path, "/v1.49") {
			case "/containers/json":
				json.NewEncoder(w).Encode([]map[string]any{{"Id": name, "Names": []string{"/identical"}}})
			case "/networks", "/images/json":
				fmt.Fprint(w, "[]")
			case "/volumes":
				fmt.Fprint(w, "{}")
			default:
				http.NotFound(w, r)
			}
		}))
		server.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert, MinVersion: tls.VersionTLS12}
		server.StartTLS()
		t.Cleanup(server.Close)
		pool := x509.NewCertPool()
		pool.AddCert(server.Certificate())
		addr := server.Listener.Addr().String()
		client, err := engine.New(engine.Options{Host: "tcp://" + addr, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, Certificates: []tls.Certificate{clientCertificate(t, name)}}, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != addr {
				t.Errorf("wrong endpoint %s for %s", address, name)
			}
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		clients[name] = client
		t.Cleanup(func() {
			if negotiations.Load() == 0 {
				t.Errorf("no API negotiation for %s", name)
			}
		})
	}
	for name, cli := range clients {
		wg.Go(func() {
			result := engine.Inventory(t.Context(), cli)
			if result.Containers.Failure != "" || len(result.Containers.Items) != 1 || result.Containers.Items[0].ID != name || result.Containers.Items[0].Names[0] != "/identical" || result.Images.Failure != "" || result.Volumes.Failure != "" || result.Networks.Failure != "" {
				t.Errorf("endpoint %s: %+v", name, result)
			}
		})
	}
	wg.Wait()
}

func TestCancellationClosesInflightRequestAndClientCanBeReused(t *testing.T) {
	started := make(chan struct{})
	disconnected := make(chan struct{})
	var once atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/_ping") {
			w.Header().Set("API-Version", "1.49")
			fmt.Fprint(w, "OK")
			return
		}
		if once.CompareAndSwap(false, true) {
			close(started)
			<-r.Context().Done()
			close(disconnected)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, "[]")
	}))
	t.Cleanup(srv.Close)
	client, err := engine.New(engine.Options{Host: "tcp://" + srv.Listener.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	r := engine.Reader{Client: client}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err := r.ListContainers(ctx, true); engine.Failure(err) != "timeout" {
		t.Fatalf("error %v classified as %s", err, engine.Failure(err))
	}
	select {
	case <-started:
	default:
		t.Fatal("request did not reach endpoint")
	}
	select {
	case <-disconnected:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled request remained connected")
	}
	if _, err := r.ListContainers(t.Context(), true); err != nil {
		t.Fatal(err)
	}
}
