package images

import (
	"crypto/sha256"
	"fmt"

	digest "github.com/opencontainers/go-digest"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

func ValidateDescriptor(descriptor ocispec.Descriptor, subject string) error {
	if err := descriptor.Digest.Validate(); err != nil {
		return fmt.Errorf("%s digest 无效: %w", subject, err)
	}
	if descriptor.Size < 0 {
		return fmt.Errorf("%s 大小无效: %d", subject, descriptor.Size)
	}
	return nil
}

func VerifyDigest(data []byte, expected digest.Digest, subject string) error {
	if err := expected.Validate(); err != nil {
		return fmt.Errorf("%s digest 无效: %w", subject, err)
	}
	actual := expected.Algorithm().FromBytes(data)
	if actual != expected {
		return fmt.Errorf("%s digest 校验失败: 期望 %s，实际 %s", subject, expected, actual)
	}
	return nil
}

func VerifyDescriptor(data []byte, descriptor ocispec.Descriptor, subject string) error {
	if err := ValidateDescriptor(descriptor, subject); err != nil {
		return err
	}
	if int64(len(data)) != descriptor.Size {
		return fmt.Errorf("%s 大小校验失败: 期望 %d，实际 %d", subject, descriptor.Size, len(data))
	}
	return VerifyDigest(data, descriptor.Digest, subject)
}
func SelectPlatform(index *ocispec.Index, platform ocispec.Platform) (*ocispec.Descriptor, error) {
	if index == nil {
		return nil, fmt.Errorf("image index required")
	}
	for i := range index.Manifests {
		d := &index.Manifests[i]
		if d.Platform != nil && d.Platform.OS == platform.OS && d.Platform.Architecture == platform.Architecture && (platform.Variant == "" || d.Platform.Variant == platform.Variant) {
			return d, nil
		}
	}
	return nil, fmt.Errorf("未找到匹配的平台: %s/%s", platform.OS, platform.Architecture)
}

type ArchiveManifest struct {
	Config   string
	Layers   []string
	RepoTags []string
}

func LayerPath(d digest.Digest) string {
	return fmt.Sprintf("%x/layer.tar", sha256.Sum256([]byte(d)))
}

func DockerManifest(m *ocispec.Manifest, tag string) ArchiveManifest {
	layers := make([]string, len(m.Layers))
	for i, d := range m.Layers {
		layers[i] = LayerPath(d.Digest)
	}
	return ArchiveManifest{Config: m.Config.Digest.Encoded() + ".json", Layers: layers, RepoTags: []string{tag}}
}
