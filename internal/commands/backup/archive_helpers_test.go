package backup

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"

	"github.com/Yui100901/docker-manager/sdk/bundle"
)

type backupArchivePartManifest = bundle.PartsManifest

func backupPartsManifestPath(p string) string                 { return bundle.PartsManifestPath(p) }
func safeExtractPath(p, r string) (string, error)             { return bundle.ExtractPath(p, r) }
func normalizeBackupManifest(m BackupManifest) BackupManifest { return bundle.NormalizeManifest(m) }
func writeChecksums(dir string) error                         { return bundle.WriteChecksums(context.Background(), dir) }
func verifyBackupChecksums(dir string) (bool, error) {
	return bundle.VerifyChecksums(context.Background(), dir)
}
func readLimitedBackupJSON(path string, n int64, v any) error { return bundle.ReadJSON(path, n, v) }
func validateRestoreJSONBudget(dir string, m BackupManifest) error {
	return bundle.ValidateJSON(dir, m, 256<<20)
}

const (
	maxBackupInspectJSONBytes        = 64 << 20
	maxBackupJSONDepth               = 128
	maxBackupManifestJSONBytes       = 16 << 20
	maxBackupJSONTotalBytes    int64 = 256 << 20
)

func fileSHA256(path string) (string, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return "", e
	}
	return fmt.Sprintf("%x", sha256.Sum256(b)), nil
}
func extractBackupArchive(path, dir string) error {
	return bundle.Extract(context.Background(), path, dir)
}
