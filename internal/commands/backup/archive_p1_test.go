package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	cryptorand "crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
)

func TestEncryptedBackupRemovesPlaintextTreeOnSuccessFailureAndCancel(t *testing.T) {
	passphrase := filepath.Join(t.TempDir(), "passphrase")
	if err := os.WriteFile(passphrase, []byte("correct horse battery staple\n"), 0600); err != nil {
		t.Fatal(err)
	}

	t.Run("success", func(t *testing.T) {
		fake := &fakeBackupDockerService{inspect: basicRestoreInspect("demo")}
		restoreFactory := replaceBackupServiceFactory(fake)
		defer restoreFactory()
		outputDir := filepath.Join(t.TempDir(), "plaintext")
		archive := filepath.Join(t.TempDir(), "bundle.tar.gz.enc")
		result, err := backupContainer(context.Background(), "demo", BackupOptions{
			OutputDir: outputDir, Bundle: true, Encrypt: true, PassphraseFile: passphrase, BundleOutput: archive,
		})
		if err != nil {
			t.Fatal(err)
		}
		if result != archive {
			t.Fatalf("result = %q, want encrypted archive %q", result, archive)
		}
		if _, err := os.Stat(outputDir); !os.IsNotExist(err) {
			t.Fatalf("plaintext tree remains after success: %v", err)
		}
		if _, err := os.Stat(archive); err != nil {
			t.Fatalf("encrypted archive missing: %v", err)
		}
	})

	t.Run("failure", func(t *testing.T) {
		fake := &fakeBackupDockerService{inspect: basicRestoreInspect("demo")}
		restoreFactory := replaceBackupServiceFactory(fake)
		defer restoreFactory()
		outputDir := filepath.Join(t.TempDir(), "plaintext")
		archive := filepath.Join(t.TempDir(), "bundle.tar.gz.enc")
		invalidKey := filepath.Join(t.TempDir(), "invalid-key.pem")
		if err := os.WriteFile(invalidKey, []byte("not a key"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := backupContainer(context.Background(), "demo", BackupOptions{
			OutputDir: outputDir, Bundle: true, Encrypt: true, PassphraseFile: passphrase, BundleOutput: archive, SigningKey: invalidKey,
		})
		if err == nil {
			t.Fatal("backupContainer() error = nil, want signing failure")
		}
		if _, err := os.Stat(outputDir); !os.IsNotExist(err) {
			t.Fatalf("plaintext tree remains after failure: %v", err)
		}
		if _, err := os.Stat(archive); !os.IsNotExist(err) {
			t.Fatalf("encrypted archive published after failure: %v", err)
		}
	})

	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		fake := &fakeBackupDockerService{inspect: basicRestoreInspect("demo"), cancelAfterSave: cancel}
		restoreFactory := replaceBackupServiceFactory(fake)
		defer restoreFactory()
		outputDir := filepath.Join(t.TempDir(), "plaintext")
		archive := filepath.Join(t.TempDir(), "bundle.tar.gz.enc")
		_, err := backupContainer(ctx, "demo", BackupOptions{
			OutputDir: outputDir, IncludeImage: true, Bundle: true, Encrypt: true, PassphraseFile: passphrase, BundleOutput: archive,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("backupContainer() error = %v, want context.Canceled", err)
		}
		if _, err := os.Stat(outputDir); !os.IsNotExist(err) {
			t.Fatalf("plaintext tree remains after cancellation: %v", err)
		}
		if _, err := os.Stat(archive); !os.IsNotExist(err) {
			t.Fatalf("encrypted archive published after cancellation: %v", err)
		}
	})
}

func TestBackupOutputsUsePrivatePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not expose Unix permission bits consistently")
	}
	fake := &fakeBackupDockerService{inspect: container.InspectResponse{
		Name: "/demo", Config: &container.Config{Image: "busybox:latest"}, HostConfig: &container.HostConfig{},
	}}
	restoreFactory := replaceBackupServiceFactory(fake)
	defer restoreFactory()
	root := t.TempDir()
	outputDir := filepath.Join(root, "backup")
	archive := filepath.Join(root, "bundle.tar.gz")
	if _, err := backupContainer(context.Background(), "demo", BackupOptions{OutputDir: outputDir, Bundle: true, BundleOutput: archive}); err != nil {
		t.Fatal(err)
	}
	assertBackupMode(t, outputDir, 0700)
	for _, name := range []string{backupManifestName, backupInspectName, backupComposeName, backupReadmeName, backupChecksumName} {
		assertBackupMode(t, filepath.Join(outputDir, name), 0600)
	}
	assertBackupMode(t, filepath.Join(outputDir, backupRestoreName), 0700)
	assertBackupMode(t, archive, 0600)
}

func TestRestoreJSONBudgetsRejectOversizedItemAndDepth(t *testing.T) {
	t.Run("oversized inspect", func(t *testing.T) {
		root := t.TempDir()
		writeTestJSON(t, filepath.Join(root, backupManifestName), basicRestoreManifest("demo"))
		inspectPath := filepath.Join(root, backupInspectName)
		if err := os.WriteFile(inspectPath, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(inspectPath, maxBackupInspectJSONBytes+1); err != nil {
			t.Fatal(err)
		}
		manifest := normalizeBackupManifest(basicRestoreManifest("demo"))
		err := validateRestoreJSONBudget(root, manifest)
		if err == nil || !strings.Contains(err.Error(), "inspect") || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("validateRestoreJSONBudget() error = %v, want inspect size limit", err)
		}
	})

	t.Run("depth", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "deep.json")
		data := strings.Repeat("[", maxBackupJSONDepth+1) + "0" + strings.Repeat("]", maxBackupJSONDepth+1)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		var value interface{}
		err := readLimitedBackupJSON(path, maxBackupManifestJSONBytes, &value)
		if err == nil || !strings.Contains(err.Error(), "depth") {
			t.Fatalf("readLimitedBackupJSON() error = %v, want depth limit", err)
		}
	})

	t.Run("cumulative bytes", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("large sparse files are not portable on Windows")
		}
		root := t.TempDir()
		manifest := BackupManifest{Version: 1}
		perFile := maxBackupJSONTotalBytes/5 + 1
		for i := 0; i < 5; i++ {
			entryPath := filepath.ToSlash(filepath.Join("containers", string(rune('a'+i))))
			entryDir := filepath.Join(root, filepath.FromSlash(entryPath))
			if err := os.MkdirAll(entryDir, 0700); err != nil {
				t.Fatal(err)
			}
			inspectPath := filepath.Join(entryDir, backupInspectName)
			if err := os.WriteFile(inspectPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(inspectPath, perFile); err != nil {
				t.Fatal(err)
			}
			manifest.Containers = append(manifest.Containers, BackupContainerManifest{
				ContainerName: string(rune('a' + i)), Path: entryPath, InspectFile: backupInspectName,
			})
		}
		writeTestJSON(t, filepath.Join(root, backupManifestName), manifest)
		err := validateRestoreJSONBudget(root, manifest)
		if err == nil || !strings.Contains(err.Error(), "restore JSON inputs") || !strings.Contains(err.Error(), "budget") {
			t.Fatalf("validateRestoreJSONBudget() error = %v, want cumulative byte budget", err)
		}
	})
}

func TestRestoreLimitsAreConfigurableDownward(t *testing.T) {
	cmd := NewRestoreCommand()
	for _, name := range []string{"max-archive-size", "max-expanded-size", "max-json-size", "max-parts"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Fatalf("restore command missing --%s", name)
		}
	}

	if _, err := parseBackupByteSize("limit", "9223372036854775807T"); err == nil || !strings.Contains(err.Error(), "byte range") {
		t.Fatalf("overflowing byte limit error = %v", err)
	}
	if _, err := resolveRestoreLimits(RestoreOptions{MaxParts: -1}); err == nil || !strings.Contains(err.Error(), "part limit") {
		t.Fatalf("negative part limit error = %v", err)
	}

	t.Run("archive bytes", func(t *testing.T) {
		archive := writeHeaderOnlyBackupArchive(t, &tar.Header{Name: "payload", Mode: 0600, Size: 0, Typeflag: tar.TypeReg})
		_, cleanup, err := resolveRestoreBackupDirWithOptions(context.Background(), archive, RestoreOptions{MaxArchiveBytes: 1})
		if cleanup != nil {
			cleanup()
		}
		if err == nil || !strings.Contains(err.Error(), "archive exceeds") {
			t.Fatalf("archive limit error = %v", err)
		}
	})

	t.Run("expanded bytes", func(t *testing.T) {
		archive := writeHeaderOnlyBackupArchive(t, &tar.Header{Name: "payload", Mode: 0600, Size: 1024, Typeflag: tar.TypeReg})
		_, cleanup, err := resolveRestoreBackupDirWithOptions(context.Background(), archive, RestoreOptions{MaxExpandedBytes: 512})
		if cleanup != nil {
			cleanup()
		}
		if err == nil || !strings.Contains(err.Error(), "expanded-size limit") {
			t.Fatalf("expanded limit error = %v", err)
		}
	})

	t.Run("parts", func(t *testing.T) {
		base, manifest := createTestSplitArchive(t, 128, 8<<10)
		if len(manifest.Parts) < 2 {
			t.Fatalf("parts = %d, want at least 2", len(manifest.Parts))
		}
		_, cleanup, err := resolveRestoreBackupDirWithOptions(context.Background(), splitPartPath(base, 1), RestoreOptions{MaxParts: 1})
		if cleanup != nil {
			cleanup()
		}
		if err == nil || !strings.Contains(err.Error(), "part limit") {
			t.Fatalf("part limit error = %v", err)
		}
	})

	t.Run("JSON total", func(t *testing.T) {
		root := t.TempDir()
		manifest := normalizeBackupManifest(basicRestoreManifest("demo"))
		writeTestJSON(t, filepath.Join(root, backupManifestName), manifest)
		writeTestJSON(t, filepath.Join(root, backupInspectName), basicRestoreInspect("demo"))
		err := validateRestoreJSONBudgetWithLimit(root, manifest, 1)
		if err == nil || !strings.Contains(err.Error(), "restore JSON inputs") {
			t.Fatalf("JSON limit error = %v", err)
		}
	})
}

func TestConfirmedDirectoryRestoreSnapshotLimitFailsBeforeDocker(t *testing.T) {
	root := t.TempDir()
	writeTestJSON(t, filepath.Join(root, backupManifestName), basicRestoreManifest("demo"))
	writeTestJSON(t, filepath.Join(root, backupInspectName), basicRestoreInspect("demo"))
	fake := &fakeBackupDockerService{}
	restoreFactory := replaceBackupServiceFactory(fake)
	defer restoreFactory()

	err := restoreBackup(context.Background(), root, RestoreOptions{
		Confirm: true, NoStart: true, SkipChecksum: true, MaxExpandedBytes: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "expanded-size limit") {
		t.Fatalf("restoreBackup() error = %v, want snapshot expanded-size limit", err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("calls = %#v, snapshot limit failure must happen before Docker access", fake.calls)
	}
}

func createTestSplitArchive(t *testing.T, splitSize int64, payloadSize int) (string, backupArchivePartManifest) {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, payloadSize)
	if _, err := cryptorand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload.bin"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "bundle.tar.gz")
	if err := createBackupArchiveWithOptions(context.Background(), source, base, backupArchiveOptions{SplitSize: splitSize}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(backupPartsManifestPath(base))
	if err != nil {
		t.Fatal(err)
	}
	var manifest backupArchivePartManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return base, manifest
}

func writeHeaderOnlyBackupArchive(t *testing.T, header *tar.Header) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "malicious.tar.gz")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(header); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertBackupMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %04o, want %04o", path, got, want)
	}
}
