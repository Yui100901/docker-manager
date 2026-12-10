package backup

import (
	"fmt"
	"os"
	"path/filepath"
)

func rejectBackupPathSymlinks(path string) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve backup artifact path: %w", err)
	}
	for current := filepath.Clean(absolute); ; current = filepath.Dir(current) {
		info, statErr := os.Lstat(current)
		if statErr == nil && backupInfoIsReparsePoint(info) {
			return fmt.Errorf("backup artifact path contains a symbolic link: %s", current)
		}
		if statErr != nil && !os.IsNotExist(statErr) {
			return fmt.Errorf("inspect backup artifact path %s: %w", current, statErr)
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
	}
}
