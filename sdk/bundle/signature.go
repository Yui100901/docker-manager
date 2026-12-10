package bundle

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxBackupKeyFileSize = 1024 * 1024

func Sign(ctx context.Context, root string, privateKey ed25519.PrivateKey) error {
	if len(privateKey) != ed25519.PrivateKeySize {
		return errors.New("invalid signing key")
	}
	checksums, err := readLimitedBackupFile(ctx, filepath.Join(root, backupChecksumName), maxBackupKeyFileSize)
	if err != nil {
		return fmt.Errorf("read checksums for signing: %w", err)
	}
	signature := ed25519.Sign(privateKey, checksums)
	encoded := base64.StdEncoding.EncodeToString(signature) + "\n"
	if err := writePrivateBackupFile(filepath.Join(root, backupSignatureName), []byte(encoded), 0600); err != nil {
		return fmt.Errorf("write backup signature: %w", err)
	}
	return nil
}

func VerifySignature(ctx context.Context, root string, publicKey ed25519.PublicKey) (string, error) {
	if publicKey == nil {
		return "not requested", nil
	}
	if len(publicKey) != ed25519.PublicKeySize {
		return "", mediaErrorf(ErrSignature, "invalid trusted public key")
	}
	checksums, err := readLimitedBackupFile(ctx, filepath.Join(root, backupChecksumName), maxBackupKeyFileSize)
	if err != nil {
		return "", mediaErrorf(ErrSignature, "read signed checksums: %w", err)
	}
	encodedSignature, err := readLimitedBackupFile(ctx, filepath.Join(root, backupSignatureName), maxBackupKeyFileSize)
	if err != nil {
		return "", mediaErrorf(ErrSignature, "read backup signature: %w", err)
	}
	signature, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(encodedSignature)))
	if err != nil {
		return "", mediaErrorf(ErrSignature, "decode backup signature: %w", err)
	}
	if len(signature) != ed25519.SignatureSize || !ed25519.Verify(publicKey, checksums, signature) {
		return "", mediaErrorf(ErrSignature, "backup signature verification failed")
	}
	return "Ed25519 签名已验证", nil
}

func requireBackupPathOutsideRoot(root, candidate, description string) error {
	rootPath, err := resolveBackupBoundaryPath(root)
	if err != nil {
		return fmt.Errorf("resolve backup root: %w", err)
	}
	candidatePath, err := resolveBackupBoundaryPath(candidate)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", description, err)
	}
	rootVolume := filepath.VolumeName(rootPath)
	candidateVolume := filepath.VolumeName(candidatePath)
	if rootVolume != "" && candidateVolume != "" && !strings.EqualFold(rootVolume, candidateVolume) {
		return nil
	}
	relative, err := filepath.Rel(rootPath, candidatePath)
	if err != nil {
		return fmt.Errorf("compare backup root and %s: %w", description, err)
	}
	if relative == "." || (!filepath.IsAbs(relative) && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
		return fmt.Errorf("%s must be outside the backup root", description)
	}
	return nil
}

func resolveBackupBoundaryPath(value string) (string, error) {
	absolute, err := filepath.Abs(value)
	if err != nil {
		return "", err
	}
	current := filepath.Clean(absolute)
	var missing []string
	for {
		if _, err := os.Lstat(current); err == nil {
			resolved, err := filepath.EvalSymlinks(current)
			if err != nil {
				return "", err
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return filepath.Clean(resolved), nil
		} else if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return filepath.Clean(absolute), nil
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

func readLimitedBackupFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var output bytes.Buffer
	limited := &io.LimitedReader{R: file, N: limit + 1}
	if err := backupCopyWithContext(ctx, &output, limited); err != nil {
		return nil, err
	}
	if int64(output.Len()) > limit {
		return nil, mediaErrorf(ErrLimit, "file exceeds %d bytes", limit)
	}
	return output.Bytes(), nil
}
