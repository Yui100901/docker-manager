// Package bundle reads and writes version 1 docker-manager offline media.
// Volumes described by this format contain metadata only. No volume payload is restored.
package bundle

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type OpenOptions struct {
	Passphrase                                      []byte
	TrustedKey                                      ed25519.PublicKey
	MaxArchiveBytes, MaxExpandedBytes, MaxJSONBytes int64
	MaxParts                                        int
	// AllowMissingChecksums permits inspection of older unsigned media.
	AllowMissingChecksums bool
	SkipChecksum          bool
}

type Archive struct {
	Dir              string
	Manifest         Manifest
	Checksum         string
	Signature        string
	VerifiedChecksum bool
	cleanup          func()
}

func (a *Archive) Close() {
	if a != nil && a.cleanup != nil {
		a.cleanup()
		a.cleanup = nil
	}
}

// Open pins a private copy of the source and verifies it before exposing its contents.
// For split media pass the first .part-001 file alongside the committed parts manifest.
func Open(ctx context.Context, source string, opts OpenOptions) (*Archive, error) {
	if opts.SkipChecksum && opts.TrustedKey != nil {
		return nil, mediaErrorf(ErrSignature, "signature trust requires checksum verification")
	}
	limits, err := resolveRestoreLimits(opts)
	if err != nil {
		return nil, err
	}
	dir, cleanup, err := resolveRestoreBackupDirWithOptions(ctx, source, opts)
	if err != nil {
		return nil, fmt.Errorf("open bundle: %w", err)
	}
	a := &Archive{Dir: dir, cleanup: cleanup, Checksum: "skipped"}
	ok := false
	defer func() {
		if !ok {
			a.Close()
		}
	}()
	a.Signature, err = VerifySignature(ctx, dir, opts.TrustedKey)
	if err != nil {
		return nil, fmt.Errorf("verify backup signature: %w", err)
	}
	if !opts.SkipChecksum {
		a.VerifiedChecksum, err = VerifyChecksums(ctx, dir)
		if err != nil {
			return nil, fmt.Errorf("verify checksums: %w", err)
		}
		if a.VerifiedChecksum {
			a.Checksum = "verified"
		} else if opts.AllowMissingChecksums && opts.TrustedKey == nil {
			a.Checksum = "missing"
		} else {
			return nil, mediaErrorf(ErrChecksum, "checksums.txt is required")
		}
	}
	a.Manifest, err = ReadManifest(dir, limits.jsonBytes)
	if err != nil {
		return nil, err
	}
	if len(a.Manifest.Containers) == 0 {
		return nil, errors.New("manifest contains no containers")
	}
	if err = ValidateJSON(dir, a.Manifest, limits.jsonBytes); err != nil {
		return nil, err
	}
	ok = true
	return a, nil
}

type PackOptions struct {
	Passphrase []byte
	SigningKey ed25519.PrivateKey
	SplitSize  int64
}

// Pack seals a prepared backup directory, generates checksums in private staging,
// optionally signs and encrypts it and returns the committed entry path.
func Pack(ctx context.Context, dir, target string, opts PackOptions) (string, error) {
	if err := requireBackupPathOutsideRoot(dir, target, "bundle output"); err != nil {
		return "", err
	}
	if opts.SplitSize < 0 || opts.SplitSize > maxBackupArchivePartBytes {
		return "", errors.New("invalid split size")
	}
	snapshot, clean, err := snapshotRestoreBackupDir(ctx, dir, defaultBackupLimits())
	if err != nil {
		return "", err
	}
	defer clean()
	m, err := readBackupManifest(snapshot)
	if err != nil {
		return "", err
	}
	if len(m.Containers) == 0 {
		return "", errors.New("manifest contains no containers")
	}
	if err = ValidateJSON(snapshot, m, maxBackupJSONTotalBytes); err != nil {
		return "", err
	}
	sig := filepath.Join(snapshot, backupSignatureName)
	if _, err = os.Stat(sig); err == nil && len(opts.SigningKey) == 0 {
		return "", errors.New("re-signing a signed backup requires a signing key")
	}
	if err = WriteChecksums(ctx, snapshot); err != nil {
		return "", err
	}
	if opts.SigningKey != nil {
		if err = Sign(ctx, snapshot, opts.SigningKey); err != nil {
			return "", err
		}
	}
	return WriteMedia(ctx, snapshot, target, opts.Passphrase, opts.SplitSize)
}

// WriteMedia compresses and optionally encrypts/splits an already prepared directory,
// preserving existing checksums and signatures. The target filename is supplied by the caller.
func WriteMedia(ctx context.Context, dir, target string, passphrase []byte, splitSize int64) (string, error) {
	if splitSize < 0 || splitSize > maxBackupArchivePartBytes {
		return "", errors.New("invalid split size")
	}
	opts := backupArchiveOptions{Encrypt: len(passphrase) > 0, Passphrase: passphrase, SplitSize: splitSize}
	target = backupArchiveOutputPath(target, opts)
	if err := createBackupArchiveWithOptions(ctx, dir, target, opts); err != nil {
		return "", err
	}
	if splitSize > 0 {
		return PartPath(target, 1), nil
	}
	return target, nil
}

// Expand opens the media for callers providing their own manifest/trust validation.
// Directory inputs are copied to private staging. Call cleanup after use.
func Expand(ctx context.Context, path string, opts OpenOptions) (string, func(), error) {
	return resolveRestoreBackupDirWithOptions(ctx, path, opts)
}
func JSONLimit(opts OpenOptions) (int64, error) {
	l, err := resolveRestoreLimits(opts)
	return l.jsonBytes, err
}
