package backup

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
)

type backupArchiveOptions struct {
	Encrypt        bool
	PassphraseFile string
	SplitSize      int64
}

func archiveOptionsFromBackup(opts BackupOptions) (backupArchiveOptions, error) {
	splitSize, err := parseBackupSize(opts.SplitSize)
	if err != nil {
		return backupArchiveOptions{}, err
	}
	if opts.Encrypt && strings.TrimSpace(opts.PassphraseFile) == "" {
		return backupArchiveOptions{}, fmt.Errorf("--encrypt requires --passphrase-file")
	}
	return backupArchiveOptions{
		Encrypt:        opts.Encrypt,
		PassphraseFile: opts.PassphraseFile,
		SplitSize:      splitSize,
	}, nil
}

func parseBackupSize(value string) (int64, error) {
	return parseBackupByteSize("split size", value)
}

func parseBackupByteSize(name, value string) (int64, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, nil
	}
	units := map[byte]int64{
		'k': 1024,
		'm': 1024 * 1024,
		'g': 1024 * 1024 * 1024,
		't': 1024 * 1024 * 1024 * 1024,
	}
	multiplier := int64(1)
	last := value[len(value)-1]
	if last >= 'A' && last <= 'Z' {
		last = last - 'A' + 'a'
	}
	if unit, ok := units[last]; ok {
		multiplier = unit
		value = strings.TrimSpace(value[:len(value)-1])
	}
	size, err := strconv.ParseInt(value, 10, 64)
	if err != nil || size <= 0 {
		return 0, fmt.Errorf("invalid %s %q", name, value)
	}
	if size > math.MaxInt64/multiplier {
		return 0, fmt.Errorf("%s exceeds the supported byte range", name)
	}
	return size * multiplier, nil
}

func readBackupPassphrase(path string) ([]byte, error) {
	data, err := readLimitedBackupFile(context.Background(), path, maxBackupKeyFileSize)
	if err != nil {
		return nil, fmt.Errorf("read passphrase file: %w", err)
	}
	passphrase := []byte(strings.TrimRight(string(data), "\r\n"))
	if len(passphrase) == 0 {
		return nil, fmt.Errorf("passphrase file is empty")
	}
	return passphrase, nil
}

func backupArchiveOutputPath(path string, opts backupArchiveOptions) string {
	if opts.Encrypt && !strings.HasSuffix(strings.ToLower(path), ".enc") {
		return path + ".enc"
	}
	return path
}
