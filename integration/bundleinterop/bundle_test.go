// Package bundleinterop_test exercises only public SDK APIs and independently built CLIs.
package bundleinterop_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/Yui100901/docker-manager/sdk/restore"
	moby "github.com/moby/moby/client"
)

type fixture struct {
	t                                *testing.T
	ctx                              context.Context
	source, target, cli, oldCLI, dir string
	targetEngine                     *restore.MobyEngine
}

func (f fixture) command(bin, host string, args ...string) ([]byte, string, error) {
	cmd := exec.CommandContext(f.ctx, bin, args...)
	cmd.Env = append(os.Environ(), "DOCKER_HOST="+host)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	return out, stderr.String(), err
}
func (f fixture) must(bin, host string, args ...string) string {
	f.t.Helper()
	out, stderr, err := f.command(bin, host, args...)
	if err != nil {
		f.t.Fatalf("%s %v: %v\n%s", filepath.Base(bin), args, err, stderr)
	}
	return strings.TrimSpace(string(out))
}
func (f fixture) state() string {
	f.t.Helper()
	var parts []string
	for _, args := range [][]string{{"ps", "-aq", "--no-trunc"}, {"image", "ls", "-q", "--no-trunc"}, {"network", "ls", "-q", "--no-trunc"}, {"volume", "ls", "-q"}} {
		rows := strings.Fields(f.must("docker", f.target, args...))
		slices.Sort(rows)
		parts = append(parts, strings.Join(rows, "\n"))
	}
	return strings.Join(parts, "\n---\n")
}

// Different Engine stores can expose the same runnable image by its config,
// platform manifest or index digest. Compare the content-addressed configs
// exported from the two actual container image IDs; those configs bind the
// architecture, entrypoint, environment and complete ordered layer diff IDs.
func (f fixture) imageConfigDigests(host string) []string {
	f.t.Helper()
	imageID := f.must("docker", host, "inspect", "-f", "{{.Image}}", "sdk-media-app")
	archive := filepath.Join(f.t.TempDir(), "image.tar")
	f.must("docker", host, "image", "save", "--output", archive, imageID)
	file, err := os.Open(archive)
	if err != nil {
		f.t.Fatal(err)
	}
	defer file.Close()
	r := tar.NewReader(file)
	var manifest []struct{ Config string }
	digests := make(map[string]string)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			f.t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		name := path.Clean(h.Name)
		if name == "manifest.json" {
			if err = json.NewDecoder(r).Decode(&manifest); err != nil {
				f.t.Fatal(err)
			}
			continue
		}
		hash := sha256.New()
		if _, err = io.Copy(hash, r); err != nil {
			f.t.Fatal(err)
		}
		digests[name] = hex.EncodeToString(hash.Sum(nil))
	}
	if len(manifest) == 0 {
		f.t.Fatal("Engine export is missing the Docker manifest")
	}
	out := make([]string, 0, len(manifest))
	for _, image := range manifest {
		digest := digests[path.Clean(image.Config)]
		if digest == "" {
			f.t.Fatalf("Engine export is missing config %s", image.Config)
		}
		out = append(out, digest)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

type credentials struct {
	pass                              []byte
	private                           ed25519.PrivateKey
	public                            ed25519.PublicKey
	passPath, publicPath, privatePath string
}

func newCredentials(t *testing.T, dir, name string) credentials {
	t.Helper()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	c := credentials{[]byte("transient-" + name + "-package-passphrase"), private, public, filepath.Join(dir, name+".pass"), filepath.Join(dir, name+".pub"), filepath.Join(dir, name+".key")}
	for path, data := range map[string][]byte{c.passPath: c.pass, c.publicPath: pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: pubDER}), c.privatePath: pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privDER})} {
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return c
}
func (c credentials) trust() bundle.OpenOptions {
	return bundle.OpenOptions{Passphrase: c.pass, TrustedKey: c.public}
}
func (c credentials) cliArgs() []string {
	if c.publicPath == "" {
		return nil
	}
	return []string{"--passphrase-file", c.passPath, "--trusted-public-key", c.publicPath}
}

func (f fixture) preview(path string, c credentials, entries int) (*bundle.Archive, restore.PlanReport) {
	f.t.Helper()
	a, err := bundle.Open(f.ctx, path, c.trust())
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(a.Close)
	sdk, err := restore.Preview(f.ctx, f.targetEngine, a, restore.Options{Source: path, Endpoint: f.target})
	if err != nil {
		f.t.Fatal(err)
	}
	read := f.must(f.cli, f.target, append([]string{"restore", path, "--dry-run", "--format", "json"}, c.cliArgs()...)...)
	var cli restore.PlanReport
	if err = json.Unmarshal([]byte(read), &cli); err != nil {
		f.t.Fatalf("CLI preview %v\n%s", err, read)
	}
	if !a.VerifiedChecksum || sdk.Checksum != "verified" || cli.Checksum != sdk.Checksum || cli.ContainerCount != entries {
		f.t.Fatalf("bad verified preview count=%d SDK checksum=%s CLI checksum=%s", cli.ContainerCount, sdk.Checksum, cli.Checksum)
	}
	if c.public != nil && (!strings.Contains(sdk.Signature, "Ed25519") || cli.Signature != sdk.Signature) {
		f.t.Fatal("signature verification differs")
	}
	// Private snapshot roots are intentionally unique.
	norm := func(r restore.PlanReport) []byte {
		r.Signature = ""
		r.Containers = slices.Clone(r.Containers)
		for i := range r.Containers {
			r.Containers[i].EntryDir = ""
			r.Containers[i].Image.ArchivePath = ""
		}
		data, err := json.Marshal(r)
		if err != nil {
			f.t.Fatal(err)
		}
		return data
	}
	if !bytes.Equal(norm(cli), norm(sdk)) {
		f.t.Fatalf("different SDK/CLI plans\nSDK %+v\nCLI %+v", sdk, cli)
	}
	return a, sdk
}

func (f fixture) reject(path string, opts bundle.OpenOptions, args []string, category string) {
	f.t.Helper()
	before := f.state()
	a, apiErr := bundle.Open(f.ctx, path, opts)
	if a != nil {
		a.Close()
	}
	_, msg, cliErr := f.command(f.cli, f.target, append([]string{"restore", path, "--dry-run", "--format", "json"}, args...)...)
	if apiErr == nil || cliErr == nil {
		f.t.Fatalf("expected %s rejection; SDK=%v CLI=%v", category, apiErr, cliErr)
	}
	for _, text := range []string{apiErr.Error(), msg} {
		if !strings.Contains(strings.ToLower(text), category) {
			f.t.Fatalf("missing %q classification: %s", category, text)
		}
	}
	if state := f.state(); before != state {
		f.t.Fatal("rejected media altered target inventory")
	}
}

func TestBundleInteroperability(t *testing.T) {
	if os.Getenv("DM_BUNDLE_LIVE") != "1" {
		t.Skip("set DM_BUNDLE_LIVE=1 on disposable fixture daemons")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	f := fixture{t: t, ctx: ctx, source: os.Getenv("DM_BUNDLE_SOURCE"), target: os.Getenv("DM_BUNDLE_TARGET"), cli: os.Getenv("DM_BUNDLE_CLI"), oldCLI: os.Getenv("DM_BUNDLE_HISTORICAL_CLI"), dir: t.TempDir()}
	if f.source == "" || f.target == "" || f.source == f.target || f.cli == "" || f.oldCLI == "" {
		t.Fatal("isolated daemon and binary paths required")
	}
	client, err := moby.New(moby.WithHost(f.target))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	f.targetEngine = restore.NewEngine(client)
	c, wrong := newCredentials(t, f.dir, "current"), newCredentials(t, f.dir, "other")
	history := filepath.Join(f.dir, "historical.tar.gz")
	// The old writer is built from the immutable pre-extraction commit.
	f.must(f.oldCLI, f.source, "backup", "sdk-media-app", "--bundle", "--output-dir", filepath.Join(f.dir, "historical-tree"), "--bundle-output", history)
	checkCopy := func() {
		t.Helper()
		for _, host := range []string{f.source, f.target} {
			if got := f.must("docker", host, "port", "sdk-media-app", "8080/tcp"); got != "127.0.0.1:34567" {
				t.Fatalf("unexpected service port on %s: %s", host, got)
			}
			if got := f.must("docker", host, "inspect", "-f", `{{range .Mounts}}{{if eq .Destination "/data"}}{{.Type}} {{.Name}}{{end}}{{end}}`, "sdk-media-app"); got != "volume sdk-media-vol" {
				t.Fatalf("unexpected /data mount on %s: %s", host, got)
			}
			if f.must("docker", host, "network", "inspect", "-f", `{{index .Labels "sdk.fixture"}}`, "sdk-media-net") != "network" || f.must("docker", host, "volume", "inspect", "-f", `{{index .Labels "sdk.fixture"}}`, "sdk-media-vol") != "volume" {
				t.Fatal("lost network or volume metadata")
			}
		}
		sourceConfigs := f.imageConfigDigests(f.source)
		targetConfigs := f.imageConfigDigests(f.target)
		if !slices.Equal(sourceConfigs, targetConfigs) {
			t.Fatalf("restored image configuration and layer identity differ: source=%v target=%v", sourceConfigs, targetConfigs)
		}
		f.must("docker", f.source, "exec", "sdk-media-app", "test", "-s", "/data/source-only")
		f.must("docker", f.target, "exec", "sdk-media-app", "test", "!", "-e", "/data/source-only")
	}
	beforePreview := f.state()
	_, plan := f.preview(history, credentials{}, 1)
	if plan.Summary.ImagesToLoad != 1 || plan.Summary.NetworksToCreate != 1 || plan.Summary.VolumesToCreate != 1 || len(plan.Containers[0].Ports) == 0 || plan.Containers[0].Volumes[0].DataAvailability != "metadata-only" {
		t.Fatalf("unexpected single-archive plan %+v", plan)
	}
	sourceClient, err := moby.New(moby.WithHost(f.source))
	if err != nil {
		t.Fatal(err)
	}
	defer sourceClient.Close()
	sealed, err := bundle.Capture(ctx, sourceClient, []string{"sdk-media-app"}, filepath.Join(f.dir, "from-sdk.tar.gz"), bundle.CaptureOptions{PackOptions: bundle.PackOptions{Passphrase: c.pass, SigningKey: c.private, SplitSize: 256 << 10}, StagingDir: f.dir})

	if err != nil {
		t.Fatal(err)
	}
	a, _ := f.preview(sealed, c, 1)
	oldPlan := f.must(f.oldCLI, f.target, append([]string{"restore", sealed, "--dry-run", "--format", "json"}, c.cliArgs()...)...)
	var old struct {
		ContainerCount int `json:"container_count"`
	}
	if json.Unmarshal([]byte(oldPlan), &old) != nil || old.ContainerCount != 1 {
		t.Fatalf("historical CLI could not preview SDK-written media:\n%s", oldPlan)
	}
	// Exercise the reverse direction with a signed merged backup from the current CLI.
	mergedBase := filepath.Join(f.dir, "merged.tar.gz")
	f.must(f.cli, f.source, "backup", "sdk-media-app", "sdk-media-side", "--merge", "--bundle", "--output-dir", filepath.Join(f.dir, "merged-tree"), "--bundle-output", mergedBase, "--encrypt", "--passphrase-file", c.passPath, "--signing-key", c.privatePath, "--split-size", "256K")
	merged := bundle.PartPath(mergedBase+".enc", 1)
	f.preview(merged, c, 2)
	// Missing part, digest mismatch, wrong signer, wrong passphrase and extraction budget.
	second := strings.TrimSuffix(sealed, "001") + "002"
	original, err := os.ReadFile(second)
	if err != nil || len(original) == 0 {
		t.Fatalf("expected multiple parts: %v", err)
	}
	if err = os.Rename(second, second+".saved"); err != nil {
		t.Fatal(err)
	}
	f.reject(sealed, c.trust(), c.cliArgs(), "part")
	if err = os.Rename(second+".saved", second); err != nil {
		t.Fatal(err)
	}
	altered := bytes.Clone(original)
	altered[0] ^= 1
	if err = os.WriteFile(second, altered, 0600); err != nil {
		t.Fatal(err)
	}
	f.reject(sealed, c.trust(), c.cliArgs(), "digest")
	if err = os.WriteFile(second, original, 0600); err != nil {
		t.Fatal(err)
	}
	wrongSigner := c
	wrongSigner.public = wrong.public
	wrongSigner.publicPath = wrong.publicPath
	f.reject(sealed, wrongSigner.trust(), wrongSigner.cliArgs(), "signature")
	wrongPass := c
	wrongPass.pass = wrong.pass
	wrongPass.passPath = wrong.passPath
	f.reject(sealed, wrongPass.trust(), wrongPass.cliArgs(), "authenticat")
	small := c.trust()
	small.MaxExpandedBytes = 128
	f.reject(sealed, small, append(c.cliArgs(), "--max-expanded-size", "128"), "limit")

	// A caller can capture both containers as one metadata-only v1 artifact.
	multi, err := bundle.Capture(ctx, sourceClient, []string{"sdk-media-app", "sdk-media-side"}, filepath.Join(f.dir, "two.tar.gz"), bundle.CaptureOptions{OmitImages: true, StagingDir: f.dir})
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := bundle.Open(ctx, multi, bundle.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer metadata.Close()
	if len(metadata.Manifest.Containers) != 2 {
		t.Fatal("multi-container capture omitted entries")
	}
	for _, entry := range metadata.Manifest.Containers {
		if entry.ImageArchive != "" {
			t.Fatal("metadata-only capture unexpectedly saved image layers")
		}
	}

	// Independently confirm the original archive via the SDK, then verify the exact
	// image, network, volume and metadata-only behavior on the receiving daemon.
	initial := f.state()
	if initial != beforePreview {
		t.Fatal("preview or media validation changed target inventory")
	}
	// Restore the actual historical bytes as well as current media.
	f.must(f.cli, f.target, "restore", history, "--confirm")
	checkCopy()
	clearSingle := func() {
		f.must("docker", f.target, "rm", "-f", "sdk-media-app")
		f.must("docker", f.target, "network", "rm", "sdk-media-net")
		f.must("docker", f.target, "volume", "rm", "sdk-media-vol")
		f.must("docker", f.target, "image", "rm", "busybox:1.36.1")
	}
	clearSingle()
	initial = f.state()
	prepared, err := restore.Prepare(ctx, f.targetEngine, a, restore.Options{Source: sealed, Endpoint: f.target})
	if err != nil {
		t.Fatal(err)
	}
	if initial != f.state() {
		t.Fatal("preparation changed target inventory")
	}
	receipt, err := restore.Apply(ctx, f.targetEngine, prepared)
	if err != nil || receipt.Outcome != restore.Committed {
		t.Fatalf("apply %s: %v", receipt.Outcome, err)
	}
	verified := map[string]bool{}
	for _, item := range receipt.Items {
		if item.Outcome == restore.Committed {
			observation, err := restore.Reconcile(ctx, f.targetEngine, item)
			if err != nil || !observation.Exists || !observation.Matches {
				t.Fatalf("observed %s %s: %+v %v", item.Kind, item.Name, observation, err)
			}
			verified[item.Kind] = true
		}
	}
	for _, kind := range []string{"image", "network", "volume", "container"} {
		if !verified[kind] {
			t.Fatalf("missing committed receipt for %s: %+v", kind, receipt)
		}
	}

	checkCopy()
	before := f.state()
	if _, err := restore.Prepare(ctx, f.targetEngine, a, restore.Options{}); !errors.Is(err, restore.ErrConflict) {
		t.Fatalf("SDK conflict %v", err)
	}
	if _, msg, err := f.command(f.cli, f.target, append([]string{"restore", sealed, "--confirm"}, c.cliArgs()...)...); err == nil || !strings.Contains(msg, "already exists") {
		t.Fatalf("CLI conflict %v %s", err, msg)
	}
	if before != f.state() {
		t.Fatal("duplicate target was mutated")
	}
	// CLI confirmation independently restores the merged form on a clean target.
	clearSingle()
	confirmed := f.must(f.cli, f.target, append([]string{"restore", merged, "--confirm", "--format", "json"}, c.cliArgs()...)...)
	var cliReceipt restore.Receipt
	if err := json.Unmarshal([]byte(confirmed), &cliReceipt); err != nil || cliReceipt.Outcome != restore.Committed {
		t.Fatalf("CLI receipt: %v %s", err, confirmed)
	}
	checkCopy()
	if f.must("docker", f.target, "inspect", "-f", "{{.State.Running}}", "sdk-media-side") != "true" {
		t.Fatal("merged restore omitted sidecar")
	}

	// Interrupt at a durable operation boundary. Refusing a foreign replacement
	// must preserve its immutable ID. Reconcile reports drift without replay.
	f.must("docker", f.target, "stop", "sdk-media-app")
	opts := restore.Options{Name: "sdk-interrupted", NoStart: true, Record: func(_ context.Context, item restore.Item) error {
		if item.Kind == "container" && item.Step == "create" {
			return context.Canceled
		}
		return nil
	}}
	interrupted, err := restore.Prepare(ctx, f.targetEngine, a, opts)
	if err != nil {
		t.Fatal(err)
	}
	recovery, err := restore.Apply(ctx, f.targetEngine, interrupted)
	if !errors.Is(err, context.Canceled) || recovery.Outcome == restore.Committed {
		t.Fatalf("interruption %v %v", err, recovery)
	}
	intent := recovery.Items[len(recovery.Items)-1]
	if intent.Kind != "container" || intent.CandidateName == "" {
		t.Fatalf("missing recoverable candidate: %+v", intent)
	}
	foreign := f.must("docker", f.target, "create", "--name", intent.CandidateName, "busybox:1.36.1", "true")
	observation, err := restore.Reconcile(ctx, f.targetEngine, intent)
	if err != nil || !observation.Exists || observation.Owned || observation.Matches || observation.ID != foreign {
		t.Fatalf("foreign recovery observation: %+v (%v)", observation, err)
	}
	if got := f.must("docker", f.target, "inspect", "-f", "{{.Id}}", intent.CandidateName); got != foreign {
		t.Fatal("foreign container was replaced")
	}
}
