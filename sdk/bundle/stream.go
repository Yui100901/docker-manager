package bundle

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// OpenReader accepts one compressed or encrypted volume. Split media use Open
// with their committed manifest, which authenticates part order and lengths.
func OpenReader(ctx context.Context, source io.Reader, opts OpenOptions) (*Archive, error) {
	limits, err := resolveRestoreLimits(opts)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp("", "dm-stream-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	reader := bufio.NewReader(source)
	name := "input.tar.gz"
	magic, _ := reader.Peek(len(backupEncryptionMagic))
	if string(magic) == backupEncryptionMagic {
		name += ".enc"
	}
	path := filepath.Join(stage, name)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	limited := &io.LimitedReader{R: reader, N: limits.archiveBytes + 1}
	copyErr := backupCopyWithContext(ctx, file, limited)
	if err = errors.Join(copyErr, file.Close()); err != nil {
		return nil, err
	}
	if limited.N == 0 {
		return nil, mediaErrorf(ErrLimit, "archive exceeds the %d-byte limit", limits.archiveBytes)
	}
	return Open(ctx, path, opts)
}

// WriteTo streams the committed archive. Use Pack to publish split media.
func WriteTo(ctx context.Context, dir string, dst io.Writer, opts PackOptions) error {
	if opts.SplitSize != 0 {
		return errors.New("split media require a destination for each part")
	}
	stage, err := os.MkdirTemp("", "dm-stream-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	path, err := Pack(ctx, dir, filepath.Join(stage, "output.tar.gz"), opts)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return backupCopyWithContext(ctx, dst, f)
}
