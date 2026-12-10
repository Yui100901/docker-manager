package bundle

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
)

func backupCopyWithContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	buf := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := src.Read(buf)
		if n > 0 {
			if wrote, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return writeErr
			} else if wrote != n {
				return io.ErrShortWrite
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				return nil
			}
			return readErr
		}
	}
}

func writePrivateBackupFile(path string, data []byte, mode os.FileMode) error {
	if err := ensurePrivateBackupDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	if err := rejectBackupPathSymlinks(path); err != nil {
		return err
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

func EntryDir(backupDir string, entry Container) (string, error) {
	if entry.Path == "" {
		return backupDir, nil
	}
	return Path(backupDir, entry.Path)
}

func ensurePrivateBackupDirectory(path string) error {
	if err := rejectBackupPathSymlinks(path); err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	if err := rejectBackupPathSymlinks(path); err != nil {
		return err
	}
	if err := os.Chmod(path, 0700); err != nil {
		return fmt.Errorf("secure backup directory %s: %w", path, err)
	}
	return nil
}

const backupWindowsReparsePointAttr = 0x400

func backupInfoIsReparsePoint(info os.FileInfo) bool {
	if info == nil || info.Mode()&os.ModeSymlink != 0 {
		return info != nil
	}
	value := reflect.ValueOf(info.Sys())
	if value.IsValid() && value.Kind() == reflect.Pointer && !value.IsNil() {
		value = value.Elem()
	}
	if !value.IsValid() || value.Kind() != reflect.Struct {
		return false
	}
	attributes := value.FieldByName("FileAttributes")
	return attributes.IsValid() && attributes.CanUint() && attributes.Uint()&backupWindowsReparsePointAttr != 0
}
