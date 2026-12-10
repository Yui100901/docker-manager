package pull

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	shared "github.com/Yui100901/docker-manager/sdk/images"
	digest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

const (
	maxConfigBlobSize   int64 = 16 * 1024 * 1024
	maxManifestBlobSize int64 = 16 * 1024 * 1024
)

var errRegistryResponseTooLarge = shared.ErrResponseTooLarge

func validateDescriptor(descriptor ocispec.Descriptor, subject string) error {
	return shared.ValidateDescriptor(descriptor, subject)
}

func validateConfigDescriptorWithLimit(descriptor ocispec.Descriptor, limit int64) error {
	if err := validateDescriptor(descriptor, "镜像 config"); err != nil {
		return err
	}
	if descriptor.Digest.Algorithm() != digest.Canonical {
		return fmt.Errorf("镜像 config digest 算法不受支持: %s", descriptor.Digest.Algorithm())
	}
	if limit <= 0 || limit > maxConfigBlobSize {
		limit = maxConfigBlobSize
	}
	if descriptor.Size > limit {
		return fmt.Errorf("镜像 config 大小 %d 超过上限 %d", descriptor.Size, limit)
	}
	return nil
}

func validateManifestDescriptorWithLimit(descriptor ocispec.Descriptor, limit int64) error {
	if err := validateDescriptor(descriptor, "平台 manifest"); err != nil {
		return err
	}
	if limit <= 0 || limit > maxManifestBlobSize {
		limit = maxManifestBlobSize
	}
	if descriptor.Size > limit {
		return fmt.Errorf("平台 manifest 大小 %d 超过上限 %d", descriptor.Size, limit)
	}
	return nil
}

func boundedReadLimit(declaredSize, maxSize int64) int64 {
	if declaredSize >= 0 && declaredSize < maxSize {
		if declaredSize == 0 {
			return 1
		}
		return declaredSize
	}
	return maxSize
}

func configBlobFileName(descriptor ocispec.Descriptor) (string, error) {
	return configBlobFileNameWithLimit(descriptor, maxConfigBlobSize)
}

func configBlobFileNameWithLimit(descriptor ocispec.Descriptor, limit int64) (string, error) {
	if err := validateConfigDescriptorWithLimit(descriptor, limit); err != nil {
		return "", err
	}

	name := descriptor.Digest.Encoded() + ".json"
	if !fs.ValidPath(name) || !filepath.IsLocal(name) || filepath.Base(name) != name {
		return "", fmt.Errorf("镜像 config 文件名不安全: %q", name)
	}
	return name, nil
}

func verifyBytesDigest(data []byte, expected digest.Digest, subject string) error {
	return shared.VerifyDigest(data, expected, subject)
}

func verifyDescriptorBytes(data []byte, descriptor ocispec.Descriptor, subject string) error {
	return shared.VerifyDescriptor(data, descriptor, subject)
}

func writeFileWithinRoot(rootPath, name string, data []byte, perm fs.FileMode) (retErr error) {
	if !fs.ValidPath(name) || !filepath.IsLocal(name) {
		return fmt.Errorf("拒绝写入根目录外路径: %q", name)
	}

	rootInfo, err := os.Lstat(rootPath)
	if err != nil {
		return err
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return fmt.Errorf("临时根目录不是实际目录: %q", rootPath)
	}

	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := root.Close(); retErr == nil && closeErr != nil {
			retErr = closeErr
		}
	}()

	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	closed := false
	keep := false
	defer func() {
		if !closed {
			_ = file.Close()
		}
		if !keep {
			_ = root.Remove(name)
		}
	}()

	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		closed = true
		return err
	}
	closed = true
	keep = true
	return nil
}
