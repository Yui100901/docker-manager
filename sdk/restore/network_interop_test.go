package restore

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/moby/moby/api/types/network"
)

func TestBridgeGatewayAcrossDocker28And29(t *testing.T) {
	// Real inspect shapes from the 28.0.4 source and 29.10.1 receiver.
	src := `{"Name":"sdk-media-net","Driver":"bridge","Scope":"local","EnableIPv4":true,"IPAM":{"Driver":"default","Options":{},"Config":[{"Subnet":"10.221.16.0/24"}]},"Labels":{"sdk.fixture":"network"}}`
	dst := `{"Name":"sdk-media-net","Id":"target-network-id","Driver":"bridge","Scope":"local","EnableIPv4":true,"IPAM":{"Driver":"default","Options":null,"Config":[{"Subnet":"10.221.16.0/24","Gateway":"10.221.16.1"}]},"Labels":{"sdk.fixture":"network"}}`
	var source, target network.Inspect
	if err := json.Unmarshal([]byte(src), &source); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(dst), &target); err != nil {
		t.Fatal(err)
	}
	if !restoredNetworkMatchesCreateRequest(source, target) || len(compareRestoreNetwork(source, target)) != 0 {
		t.Fatal("auto-assigned gateway blocks creation or reuse")
	}
	if restoreNetworkCreateIPAM(source.IPAM).Config[0].Gateway.IsValid() {
		t.Fatal("create should leave an unrequested gateway to the daemon")
	}
	e := &receiptEngine{net: target, images: map[string]string{"busybox:latest": "image-id"}}
	var archives []*bundle.Archive
	for i, name := range []string{"demo", "side"} {
		a := mdArchive(t, basicRestoreInspect(name))
		a.Manifest.Containers[0].ContainerName = name
		a.Manifest.Containers[0].Networks = []bundle.ResourceRef{{Name: source.Name, File: "network.json"}}
		raw := src
		if i > 0 {
			raw = dst
		}
		if err := os.WriteFile(filepath.Join(a.Dir, "network.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		archives = append(archives, a)
	}
	if err := ValidateSet(t.Context(), e, archives, Options{}); err != nil {
		t.Fatalf("merged entries and existing network: %v", err)
	}
	for _, fp := range []string{fingerprint(newRestoreNetworkFingerprint(source)), fingerprint(newRestoreNetworkFingerprint(target)), fingerprint(effectiveNetworkDefinition(newRestoreNetworkFingerprint(source)))} {
		item := Item{Kind: "network", DaemonID: "fixture-engine", Name: source.Name, ID: target.ID, Fingerprint: fp}
		o, err := Reconcile(t.Context(), e, item)
		if err != nil || !o.Matches || o.Owned {
			t.Fatalf("historical/new receipt %+v: %v", o, err)
		}
	}
	e.net.IPAM.Config[0].Gateway = netip.MustParseAddr("10.221.16.9")
	if restoredNetworkMatchesCreateRequest(source, e.net) || len(compareRestoreNetwork(source, e.net)) == 0 {
		t.Fatal("unexpected gateway was accepted")
	}
	if err := ValidateSet(t.Context(), e, archives, Options{}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected drift: %v", err)
	}
	source.IPAM.Config[0].Gateway = netip.MustParseAddr("10.221.16.8")
	if restoredNetworkMatchesCreateRequest(source, e.net) {
		t.Fatal("different explicit gateways matched")
	}
}
