package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	cryptorand "crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecryptRejectsOversizedChunkBeforeAllocation(t *testing.T) {
	var encrypted bytes.Buffer
	encrypted.WriteString(backupEncryptionMagic)
	encrypted.Write(make([]byte, backupEncryptionSaltSize+backupEncryptionPrefixSize))
	if err := binary.Write(&encrypted, binary.BigEndian, uint32(backupEncryptionChunkSize+16+1)); err != nil {
		t.Fatal(err)
	}
	var plaintext bytes.Buffer
	err := decryptBackupArchiveStream(context.Background(), &encrypted, &plaintext, []byte("secret"))
	if err == nil || !strings.Contains(err.Error(), "chunk length") {
		t.Fatalf("decryptBackupArchiveStream() error = %v, want chunk length rejection", err)
	}
	if plaintext.Len() != 0 {
		t.Fatalf("plaintext length = %d, want no allocation-backed output", plaintext.Len())
	}
}

func TestExtractBackupArchiveEnforcesHeaderBudgets(t *testing.T) {
	t.Run("single file size", func(t *testing.T) {
		archive := writeHeaderOnlyBackupArchive(t, &tar.Header{
			Name:     "oversized.bin",
			Mode:     0600,
			Typeflag: tar.TypeReg,
			Size:     maxBackupArchiveFileBytes + 1,
		})
		err := extractBackupArchive(archive, filepath.Join(t.TempDir(), "extract"))
		if err == nil || !strings.Contains(err.Error(), "file") || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("extractBackupArchive() error = %v, want file-size limit", err)
		}
	})

	t.Run("path length", func(t *testing.T) {
		archive := writeHeaderOnlyBackupArchive(t, &tar.Header{
			Name:     strings.Repeat("a", maxBackupArchivePathBytes+1),
			Mode:     0600,
			Typeflag: tar.TypeReg,
			Size:     0,
		})
		err := extractBackupArchive(archive, filepath.Join(t.TempDir(), "extract"))
		if err == nil || !strings.Contains(err.Error(), "path") || !strings.Contains(err.Error(), "limit") {
			t.Fatalf("extractBackupArchive() error = %v, want path limit", err)
		}
	})

	t.Run("unsupported link", func(t *testing.T) {
		archive := writeHeaderOnlyBackupArchive(t, &tar.Header{
			Name:     "linked",
			Linkname: "target",
			Mode:     0777,
			Typeflag: tar.TypeSymlink,
		})
		err := extractBackupArchive(archive, filepath.Join(t.TempDir(), "extract"))
		if err == nil || !strings.Contains(err.Error(), "unsupported entry type") {
			t.Fatalf("extractBackupArchive() error = %v, want link rejection", err)
		}
	})
}

func TestExtractBackupArchiveAcceptsLegacyNULRegularType(t *testing.T) {
	const payload = "legacy regular file"
	var rawArchive bytes.Buffer
	tarWriter := tar.NewWriter(&rawArchive)
	if err := tarWriter.WriteHeader(&tar.Header{
		Name:     "legacy.txt",
		Mode:     0600,
		Size:     int64(len(payload)),
		Typeflag: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tarWriter.Write([]byte(payload)); err != nil {
		t.Fatal(err)
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}

	// Older archives used a NUL typeflag for a regular file. archive/tar
	// normalizes it before returning the header.
	archivePath := filepath.Join(t.TempDir(), "legacy.tar.gz")
	archiveFile, err := os.OpenFile(archivePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	gzipWriter := gzip.NewWriter(archiveFile)
	if _, err := gzipWriter.Write(rawArchive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gzipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := archiveFile.Close(); err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(t.TempDir(), "extract")
	if err := extractBackupArchive(archivePath, destination); err != nil {
		t.Fatalf("extract legacy archive: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(destination, "legacy.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != payload {
		t.Fatalf("legacy payload = %q, want %q", got, payload)
	}
}

func TestBackupTarBudgetBoundsEntriesPathsAndExpandedBytes(t *testing.T) {
	entryBudget := backupTarBudget{entries: maxBackupArchiveEntries - 1}
	if err := entryBudget.Add("last", 0, false); err != nil {
		t.Fatal(err)
	}
	if err := entryBudget.Add("too-many", 0, false); err == nil || !strings.Contains(err.Error(), "entry limit") {
		t.Fatalf("entry budget error = %v, want entry limit", err)
	}

	var pathBudget backupTarBudget
	if err := pathBudget.Add(strings.Repeat("p", maxBackupArchivePathBytes+1), 0, false); err == nil || !strings.Contains(err.Error(), "path") {
		t.Fatalf("path budget error = %v, want path limit", err)
	}

	expandedBudget := backupTarBudget{bytes: maxBackupArchiveExpandedBytes - 10}
	if err := expandedBudget.Add("bomb", 11, true); err == nil || !strings.Contains(err.Error(), "expanded-size") {
		t.Fatalf("expanded budget error = %v, want gzip expansion limit", err)
	}
}

func TestSplitArchiveCommitManifestAndDigestValidation(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	payload := bytes.Repeat([]byte("split-archive-payload"), 200)
	if err := os.WriteFile(filepath.Join(source, "payload.bin"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "bundle.tar.gz")
	if err := createBackupArchiveWithOptions(context.Background(), source, base, backupArchiveOptions{SplitSize: 128}); err != nil {
		t.Fatal(err)
	}
	manifestData, err := os.ReadFile(PartsManifestPath(base))
	if err != nil {
		t.Fatal(err)
	}
	var manifest PartsManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Commit != "complete" || len(manifest.Parts) < 2 || !validBackupSHA256(manifest.ArchiveSHA256) {
		t.Fatalf("parts manifest = %#v, want committed ordered digests", manifest)
	}
	for i, part := range manifest.Parts {
		if part.Index != i+1 || part.Name != filepath.Base(PartPath(base, i+1)) || part.Size <= 0 || !validBackupSHA256(part.SHA256) {
			t.Fatalf("part[%d] = %#v, want canonical index/name/size/digest", i, part)
		}
	}
	joined := filepath.Join(root, "joined.tar.gz")
	if err := joinBackupArchivePartsWithContext(context.Background(), PartPath(base, 1), joined); err != nil {
		t.Fatalf("joinBackupArchivePartsWithContext() error = %v", err)
	}

	partPath := PartPath(base, 1)
	partData, err := os.ReadFile(partPath)
	if err != nil {
		t.Fatal(err)
	}
	partData[0] ^= 0xff
	if err := os.WriteFile(partPath, partData, 0600); err != nil {
		t.Fatal(err)
	}
	tamperedOutput := filepath.Join(root, "tampered.tar.gz")
	err = joinBackupArchivePartsWithContext(context.Background(), PartPath(base, 1), tamperedOutput)
	if err == nil || !strings.Contains(err.Error(), "digest mismatch") {
		t.Fatalf("join tampered parts error = %v, want digest mismatch", err)
	}
	if _, statErr := os.Stat(tamperedOutput); !os.IsNotExist(statErr) {
		t.Fatalf("tampered join output remains after failure: %v", statErr)
	}
}

func TestSplitArchiveRequiresCommittedContinuousManifest(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "bundle.tar.gz")
	if err := os.WriteFile(PartPath(base, 1), []byte("one"), 0600); err != nil {
		t.Fatal(err)
	}
	err := joinBackupArchivePartsWithContext(context.Background(), PartPath(base, 1), filepath.Join(root, "joined"))
	if err == nil || !strings.Contains(err.Error(), "committed backup parts manifest") {
		t.Fatalf("join without manifest error = %v, want commit rejection", err)
	}
}

func TestSplitArchiveRejectsMissingAndUnexpectedParts(t *testing.T) {
	t.Run("missing middle part", func(t *testing.T) {
		base, manifest := createTestSplitArchive(t, 256, 8<<10)
		if len(manifest.Parts) < 3 {
			t.Fatalf("parts = %d, want at least 3", len(manifest.Parts))
		}
		if err := os.Remove(PartPath(base, 2)); err != nil {
			t.Fatal(err)
		}
		output := filepath.Join(t.TempDir(), "joined.tar.gz")
		err := joinBackupArchivePartsWithContext(context.Background(), PartPath(base, 1), output)
		if err == nil || !strings.Contains(err.Error(), "part 2") {
			t.Fatalf("join missing part error = %v, want contiguous part rejection", err)
		}
		if _, statErr := os.Stat(output); !os.IsNotExist(statErr) {
			t.Fatalf("join output remains after missing part: %v", statErr)
		}
	})

	t.Run("unexpected numeric part", func(t *testing.T) {
		base, manifest := createTestSplitArchive(t, 256, 8<<10)
		extra := PartPath(base, len(manifest.Parts)+1)
		if err := os.WriteFile(extra, []byte("uncommitted"), 0600); err != nil {
			t.Fatal(err)
		}
		err := joinBackupArchivePartsWithContext(context.Background(), PartPath(base, 1), filepath.Join(t.TempDir(), "joined.tar.gz"))
		if err == nil || !strings.Contains(err.Error(), "unexpected backup archive part") {
			t.Fatalf("join extra part error = %v, want unexpected part rejection", err)
		}
	})
}

func TestSplitArchivePartCountLimitLeavesNoPublishedFiles(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	payload := make([]byte, 8<<10)
	if _, err := cryptorand.Read(payload); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "random.bin"), payload, 0600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "limited.tar.gz")
	err := createBackupArchiveWithOptions(context.Background(), source, base, backupArchiveOptions{SplitSize: 1})
	if err == nil || !strings.Contains(err.Error(), "part limit") {
		t.Fatalf("create split archive error = %v, want part-count limit", err)
	}
	paths, globErr := filepath.Glob(base + ".part-*")
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(paths) != 0 {
		t.Fatalf("partial split archive was published: %#v", paths)
	}
	if _, statErr := os.Stat(PartsManifestPath(base)); !os.IsNotExist(statErr) {
		t.Fatalf("parts commit manifest exists after failure: %v", statErr)
	}
}

func TestSplitArchiveManifestCollisionRollsBackPublishedParts(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), bytes.Repeat([]byte("payload"), 512), 0600); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(root, "bundle.tar.gz")
	manifestPath := PartsManifestPath(base)
	if err := os.WriteFile(manifestPath, []byte("keep-existing-marker"), 0600); err != nil {
		t.Fatal(err)
	}

	err := createBackupArchiveWithOptions(context.Background(), source, base, backupArchiveOptions{SplitSize: 128})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("create split archive error = %v, want existing manifest rejection", err)
	}
	parts, globErr := filepath.Glob(base + ".part-*")
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(parts) != 0 {
		t.Fatalf("parts remain after failed commit marker publication: %#v", parts)
	}
	marker, readErr := os.ReadFile(manifestPath)
	if readErr != nil || string(marker) != "keep-existing-marker" {
		t.Fatalf("preexisting commit marker changed: content=%q error=%v", marker, readErr)
	}
	staging, globErr := filepath.Glob(filepath.Join(root, ".dm-backup-staging-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(staging) != 0 {
		t.Fatalf("staging remains after failed commit marker publication: %#v", staging)
	}
}

func TestSplitArchiveRecoversInterruptedPublishedPartsAndRetries(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "bundle.tar.gz")
	interruptedPayload := bytes.Repeat([]byte("interrupted"), 80)
	simulateInterruptedSplitPublish(t, base, 64, interruptedPayload, false)

	parts, err := filepath.Glob(base + ".part-*")
	if err != nil || len(parts) < 2 {
		t.Fatalf("interrupted parts = %#v, error=%v", parts, err)
	}
	if _, err := os.Stat(backupSplitTransactionPath(base)); err != nil {
		t.Fatalf("pending marker missing after simulated crash: %v", err)
	}

	retryPayload := bytes.Repeat([]byte("retry"), 100)
	retry, err := newSplitFileWriter(context.Background(), base, 64)
	if err != nil {
		t.Fatalf("newSplitFileWriter() retry error = %v", err)
	}
	if _, err := retry.Write(retryPayload); err != nil {
		t.Fatal(err)
	}
	if err := retry.Close(); err != nil {
		t.Fatalf("retry Close() error = %v", err)
	}

	joined := filepath.Join(root, "joined")
	if err := joinBackupArchivePartsWithContext(context.Background(), PartPath(base, 1), joined); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(joined)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, retryPayload) {
		t.Fatalf("joined retry payload length=%d, want %d", len(data), len(retryPayload))
	}
	if _, err := os.Stat(backupSplitTransactionPath(base)); !os.IsNotExist(err) {
		t.Fatalf("pending marker remains after retry: %v", err)
	}
	staging, err := filepath.Glob(filepath.Join(root, ".dm-backup-staging-*"))
	if err != nil || len(staging) != 0 {
		t.Fatalf("staging remains after retry: paths=%#v error=%v", staging, err)
	}
}

func TestSplitArchiveActiveWriterCannotBeRecoveredByConcurrentWriter(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "bundle.tar.gz")
	active, err := newSplitFileWriter(context.Background(), base, 64)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := active.Write([]byte("active")); err != nil {
		t.Fatal(err)
	}

	_, err = newSplitFileWriter(context.Background(), base, 64)
	if err == nil || !errors.Is(err, errBackupTransactionLocked) {
		t.Fatalf("concurrent newSplitFileWriter() error = %v, want active transaction rejection", err)
	}
	if _, err := os.Stat(backupSplitTransactionPath(base)); err != nil {
		t.Fatalf("active pending marker was changed: %v", err)
	}
	if err := active.Abort(); err != nil {
		t.Fatalf("active Abort() error = %v", err)
	}
}

func TestSplitArchiveRecoveryDoesNotDeleteForeignPart(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "bundle.tar.gz")
	simulateInterruptedSplitPublish(t, base, 64, bytes.Repeat([]byte("payload"), 100), false)

	partPath := PartPath(base, 1)
	partData, err := os.ReadFile(partPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(partPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partPath, partData, 0600); err != nil {
		t.Fatal(err)
	}

	_, err = newSplitFileWriter(context.Background(), base, 64)
	if err == nil || !strings.Contains(err.Error(), "unowned split backup part") {
		t.Fatalf("recovery error = %v, want unowned part rejection", err)
	}
	data, readErr := os.ReadFile(partPath)
	if readErr != nil || !bytes.Equal(data, partData) {
		t.Fatalf("foreign part changed: data=%q error=%v", data, readErr)
	}
	if _, err := os.Stat(backupSplitTransactionPath(base)); err != nil {
		t.Fatalf("pending marker removed after ownership conflict: %v", err)
	}
}

func TestSplitArchiveRecoveryPreservesCommittedParts(t *testing.T) {
	root := t.TempDir()
	base := filepath.Join(root, "bundle.tar.gz")
	simulateInterruptedSplitPublish(t, base, 64, bytes.Repeat([]byte("committed"), 100), true)

	partPath := PartPath(base, 1)
	partData, err := os.ReadFile(partPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = newSplitFileWriter(context.Background(), base, 64)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("new writer error = %v, want committed artifact rejection", err)
	}
	after, readErr := os.ReadFile(partPath)
	if readErr != nil || !bytes.Equal(after, partData) {
		t.Fatalf("committed part changed: data=%q error=%v", after, readErr)
	}
	if _, err := os.Stat(PartsManifestPath(base)); err != nil {
		t.Fatalf("committed manifest changed: %v", err)
	}
	if _, err := os.Stat(backupSplitTransactionPath(base)); !os.IsNotExist(err) {
		t.Fatalf("stale pending marker remains beside committed archive: %v", err)
	}
}

func TestArchiveFailureDoesNotPublishAndRejectsSymlinkComponents(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "payload"), []byte("payload"), 0600); err != nil {
		t.Fatal(err)
	}
	linkedSource := filepath.Join(source, "linked")
	if err := os.Symlink(filepath.Join(source, "payload"), linkedSource); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	archive := filepath.Join(root, "bundle.tar.gz")
	err := createBackupArchive(source, archive)
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("createBackupArchive() error = %v, want source symlink rejection", err)
	}
	if _, statErr := os.Lstat(archive); !os.IsNotExist(statErr) {
		t.Fatalf("archive was published after failure: %v", statErr)
	}
	staging, err := filepath.Glob(filepath.Join(root, ".dm-backup-staging-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(staging) != 0 {
		t.Fatalf("staging directories remain after failure: %#v", staging)
	}
	if err := os.Remove(linkedSource); err != nil {
		t.Fatal(err)
	}

	preexisting := filepath.Join(root, "preexisting.tar.gz")
	if err := os.WriteFile(preexisting, []byte("keep-existing"), 0600); err != nil {
		t.Fatal(err)
	}
	err = createBackupArchive(source, preexisting)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("createBackupArchive(preexisting output) error = %v", err)
	}
	if content, readErr := os.ReadFile(preexisting); readErr != nil || string(content) != "keep-existing" {
		t.Fatalf("preexisting archive changed: content=%q error=%v", content, readErr)
	}

	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	linkedOutput := filepath.Join(root, "linked-output.tar.gz")
	if err := os.Symlink(target, linkedOutput); err != nil {
		t.Skipf("output symbolic links unavailable: %v", err)
	}
	err = createBackupArchive(source, linkedOutput)
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatalf("createBackupArchive(symlink output) error = %v", err)
	}
	content, readErr := os.ReadFile(target)
	if readErr != nil || string(content) != "keep" {
		t.Fatalf("symlink target changed: content=%q error=%v", content, readErr)
	}
}

func createTestSplitArchive(t *testing.T, splitSize int64, payloadSize int) (string, PartsManifest) {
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
	data, err := os.ReadFile(PartsManifestPath(base))
	if err != nil {
		t.Fatal(err)
	}
	var manifest PartsManifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return base, manifest
}

func simulateInterruptedSplitPublish(t *testing.T, base string, partSize int64, payload []byte, publishManifest bool) {
	t.Helper()
	writer, err := newSplitFileWriter(context.Background(), base, partSize)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := writer.finalizeCurrentPart(); err != nil {
		t.Fatal(err)
	}
	manifestPath, err := writer.writePartsManifest()
	if err != nil {
		t.Fatal(err)
	}
	for i, stagedPath := range writer.stagedPaths {
		finalPath := writer.finalPaths[i]
		if err := publishBackupStagedFile(stagedPath, finalPath); err != nil {
			t.Fatal(err)
		}
		writer.published = append(writer.published, backupPublishedArtifact{stagedPath: stagedPath, finalPath: finalPath})
	}
	if publishManifest {
		finalManifestPath := PartsManifestPath(base)
		if err := publishBackupStagedFile(manifestPath, finalManifestPath); err != nil {
			t.Fatal(err)
		}
		writer.published = append(writer.published, backupPublishedArtifact{stagedPath: manifestPath, finalPath: finalManifestPath})
	}
	if err := unlockBackupTransactionFile(writer.transaction); err != nil {
		t.Fatal(err)
	}
	if err := writer.transaction.Close(); err != nil {
		t.Fatal(err)
	}
	writer.transaction = nil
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
