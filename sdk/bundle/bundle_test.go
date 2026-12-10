package bundle_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

func legacyDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	// The original single-container format uses top-level fields instead of containers[].
	manifest := map[string]any{"version": 1, "container_name": "legacy", "inspect_file": "container.inspect.json"}
	m, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"manifest.json": m, "container.inspect.json": []byte("{}")} {
		if err = os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAuthenticatedStreamAndLegacyIdentity(t *testing.T) {
	dir := legacyDirectory(t)
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("fixture passphrase")
	var out bytes.Buffer
	if err = bundle.WriteTo(t.Context(), dir, &out, bundle.PackOptions{SigningKey: private, Passphrase: key}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(dir, "checksums.txt")); !os.IsNotExist(err) {
		t.Fatal("modified source")
	}
	opts := bundle.OpenOptions{TrustedKey: pub, Passphrase: key}
	a, err := bundle.OpenReader(t.Context(), bytes.NewReader(out.Bytes()), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if !a.VerifiedChecksum || a.Manifest.Containers[0].ContainerName != "legacy" {
		t.Fatalf("unexpected archive %+v", a)
	}
	other, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		opts bundle.OpenOptions
		want error
	}{
		{bundle.OpenOptions{TrustedKey: other, Passphrase: key}, bundle.ErrSignature},
		{bundle.OpenOptions{Passphrase: []byte("wrong")}, bundle.ErrDecryption},
		{bundle.OpenOptions{Passphrase: key, MaxArchiveBytes: 16}, bundle.ErrLimit},
		{bundle.OpenOptions{Passphrase: key, MaxExpandedBytes: 2}, bundle.ErrLimit},
	} {
		if _, err = bundle.OpenReader(t.Context(), bytes.NewReader(out.Bytes()), tc.opts); !errors.Is(err, tc.want) {
			t.Fatalf("got %v, want %v", err, tc.want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = bundle.OpenReader(ctx, bytes.NewReader(out.Bytes()), opts); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestCommittedSplitMedia(t *testing.T) {
	dir := legacyDirectory(t)
	key := []byte("split test passphrase")
	entry, err := bundle.Pack(t.Context(), dir, filepath.Join(t.TempDir(), "backup.tgz"), bundle.PackOptions{Passphrase: key, SplitSize: 97})
	if err != nil {
		t.Fatal(err)
	}
	a, err := bundle.Open(t.Context(), entry, bundle.OpenOptions{Passphrase: key})
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	if err = os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	if _, err = bundle.Open(t.Context(), entry, bundle.OpenOptions{Passphrase: key}); !errors.Is(err, bundle.ErrPart) || !errors.Is(err, os.ErrNotExist) {
		t.Fatal("accepted missing part")
	}
}
