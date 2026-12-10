package backup

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"docker-manager/internal/resourcefilter"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

func normalizeContainerName(name string) string {
	return resourcefilter.NormalizeContainerName(name)
}

func defaultBackupDir(now time.Time, containerName string) string {
	return filepath.Join(backupRoot, safeBackupName(containerName)+"-"+now.Format("20060102-150405"))
}

func defaultBackupBatchDir(now time.Time) string {
	return filepath.Join(backupRoot, "batch-"+now.Format("20060102-150405"))
}

func safeBackupName(name string) string {
	name = normalizeContainerName(name)
	var sb strings.Builder
	for _, r := range name {
		if r >= 'a' && r <= 'z' ||
			r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' {
			sb.WriteRune(r)
			continue
		}
		switch r {
		case '.', '-', '_':
			sb.WriteRune(r)
		default:
			sb.WriteRune('_')
		}
	}
	if sb.Len() == 0 {
		return "resource"
	}
	return sb.String()
}

func isBuiltinNetwork(name string) bool {
	switch name {
	case "", "bridge", "host", "none":
		return true
	default:
		return false
	}
}
func isBackupArchive(path string) bool {
	lower := strings.ToLower(path)
	return strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
}

func isEncryptedBackupArchive(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".enc")
}

func isBackupArchivePart(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".part-001")
}

func createBackupArchive(sourceDir, archivePath string) error {
	return createBackupArchiveWithContext(context.Background(), sourceDir, archivePath)
}

func createBackupArchiveWithContext(ctx context.Context, sourceDir, archivePath string) error {
	return createBackupArchiveWithOptions(ctx, sourceDir, archivePath, backupArchiveOptions{})
}

func createBackupArchiveWithOptions(ctx context.Context, dir, target string, o backupArchiveOptions) error {
	var key []byte
	var err error
	if o.Encrypt {
		key, err = readBackupPassphrase(o.PassphraseFile)
		if err != nil {
			return err
		}
	}
	_, err = bundle.WriteMedia(ctx, dir, target, key, o.SplitSize)
	return err
}
func openLimits(o RestoreOptions) bundle.OpenOptions {
	return bundle.OpenOptions{MaxArchiveBytes: o.MaxArchiveBytes, MaxExpandedBytes: o.MaxExpandedBytes, MaxJSONBytes: o.MaxJSONBytes, MaxParts: o.MaxParts}
}
func resolveRestoreBackupDirWithOptions(ctx context.Context, source string, o RestoreOptions) (string, func(), error) {
	opts := openLimits(o)
	if _, err := bundle.JSONLimit(opts); err != nil {
		return "", nil, err
	}
	if !isBackupArchive(source) && !isEncryptedBackupArchive(source) && !isBackupArchivePart(source) {
		if o.TrustedPublicKey != "" {
			if err := requireBackupKeyOutsideRoot(source, o.TrustedPublicKey, "trusted public key"); err != nil {
				return "", nil, err
			}
		}
		if !o.Confirm || o.DryRun {
			return source, nil, nil
		}
	}
	if isEncryptedBackupArchive(strings.TrimSuffix(source, ".part-001")) && o.PassphraseFile != "" {
		var err error
		opts.Passphrase, err = readBackupPassphrase(o.PassphraseFile)
		if err != nil {
			return "", nil, err
		}
	}
	return bundle.Expand(ctx, source, opts)
}
func readBackupManifest(dir string) (BackupManifest, error) { return bundle.ReadManifest(dir, 0) }
func readBackupManifestWithLimit(dir string, n int64) (BackupManifest, error) {
	return bundle.ReadManifest(dir, n)
}
func backupFilePath(dir, rel string) (string, error) { return bundle.Path(dir, rel) }
func splitPartPath(base string, i int) string        { return bundle.PartPath(base, i) }
