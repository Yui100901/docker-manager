package backup

import (
	"context"
	"docker-manager/internal/docker"
	"docker-manager/internal/sensitive"
	"encoding/json"
	"fmt"
	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"github.com/moby/moby/api/types/container"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

func writeComposeFile(path string, inspect container.InspectResponse) error {
	converted, err := docker.ConvertDockerType[container.InspectResponse](inspect)
	if err != nil {
		return err
	}
	parsed, err := runconfig.Normalize(context.Background(), converted, runconfig.Options{
		PreserveVolumes: true,
		RedactProfile:   string(sensitive.DefaultProfile()),
	})
	if err != nil {
		return err
	}
	result := newBackupComposeResult([]runconfig.ParsedResult{parsed})
	return writePrivateBackupFile(path, []byte(result.DockerComposeFileString()), 0600)
}

type backupComposeResult struct {
	ComposeMap map[string]runconfig.ComposeService
}

func newBackupComposeResult(results []runconfig.ParsedResult) *backupComposeResult {
	result := &backupComposeResult{ComposeMap: map[string]runconfig.ComposeService{}}
	for _, item := range results {
		result.ComposeMap[item.Name] = item.Compose
	}
	return result
}

func (result *backupComposeResult) DockerComposeFileString() string {
	volumes, networks := buildBackupTopLevelComposeMeta(result.ComposeMap)
	yml, _ := yaml.Marshal(runconfig.ComposeFile{Services: result.ComposeMap, Volumes: volumes, Networks: networks})
	return string(yml)
}

func buildBackupTopLevelComposeMeta(services map[string]runconfig.ComposeService) (map[string]interface{}, map[string]interface{}) {
	volumes := map[string]interface{}{}
	networks := map[string]interface{}{}
	for _, svc := range services {
		for _, volume := range svc.Volumes {
			parts := strings.SplitN(volume, ":", 2)
			if len(parts) != 2 {
				continue
			}
			name := parts[0]
			if !strings.Contains(name, "/") && !strings.Contains(name, "\\") {
				volumes[name] = map[string]interface{}{"external": false}
			}
		}
		networkMode := strings.TrimSpace(svc.NetworkMode)
		if isBackupCustomNetwork(networkMode) {
			networks[networkMode] = map[string]interface{}{"external": false}
		}
	}
	if len(volumes) == 0 {
		volumes = nil
	}
	if len(networks) == 0 {
		networks = nil
	}
	return volumes, networks
}

func isBackupCustomNetwork(name string) bool {
	switch name {
	case "", "default", "bridge", "host", "none":
		return false
	default:
		return !strings.HasPrefix(name, "container:") && !strings.HasPrefix(name, "service:")
	}
}

func writeJSONFile(path string, value interface{}) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateBackupFile(path, append(data, '\n'), 0600)
}

func writeBackupBundleArtifactsWithContext(ctx context.Context, outputDir string, manifest BackupManifest) error {
	if err := checkBackupContext(ctx); err != nil {
		return err
	}
	if err := writeBackupReadme(filepath.Join(outputDir, backupReadmeName), manifest); err != nil {
		return fmt.Errorf("write readme: %w", err)
	}
	if err := checkBackupContext(ctx); err != nil {
		return err
	}
	if err := writeRestoreScript(filepath.Join(outputDir, backupRestoreName)); err != nil {
		return fmt.Errorf("write restore script: %w", err)
	}
	if err := writeChecksumsWithContext(ctx, outputDir); err != nil {
		return fmt.Errorf("write checksums: %w", err)
	}
	return nil
}

func writeBackupReadme(path string, manifest BackupManifest) error {
	var sb strings.Builder
	sb.WriteString("# docker-manager offline backup\n\n")
	sb.WriteString("## Backup metadata\n\n")
	sb.WriteString("- Created at: `" + manifest.CreatedAt + "`\n")
	sb.WriteString("- Created by: `dm " + valueOrUnknown(manifest.Tool.Version) + "`\n")
	sb.WriteString("- Source commit: `" + valueOrUnknown(manifest.Tool.Commit) + "`\n")
	sb.WriteString("- Source build date: `" + valueOrUnknown(manifest.Tool.BuildDate) + "`\n")
	sb.WriteString("- Source platform: `" + valueOrUnknown(manifest.SourcePlatform) + "`\n\n")
	sb.WriteString("## Contents\n\n")
	sb.WriteString("- `manifest.json`: migration manifest; `containers` contains one or more container entries\n")
	if len(manifest.Containers) == 1 && manifest.Containers[0].Path == "" {
		sb.WriteString("- `container.inspect.json`: Docker inspect JSON\n")
		sb.WriteString("- `docker-compose.yml`: compose generated from the container\n")
		if manifest.Containers[0].ImageArchive != "" {
			sb.WriteString("- `" + manifest.Containers[0].ImageArchive + "`: image archive\n")
		}
		if len(manifest.Containers[0].Networks) > 0 {
			sb.WriteString("- `networks/`: network metadata\n")
		}
		if len(manifest.Containers[0].Volumes) > 0 {
			sb.WriteString("- `volumes/`: volume metadata\n")
		}
	} else {
		sb.WriteString("- `containers/`: per-container backup directories\n")
	}
	sb.WriteString("- `checksums.txt`: SHA256 checksums\n")
	sb.WriteString("- `checksums.txt.sig`: optional Ed25519 signature created with `dm backup --signing-key`\n")
	sb.WriteString("- `restore.sh`: helper restore script\n\n")
	sb.WriteString("## Prerequisites\n\n")
	sb.WriteString("- Install `dm` on the target host and make sure it is available in `PATH`.\n")
	sb.WriteString("- The target host must be able to reach a running Docker daemon with permission to load images and create networks, volumes and containers.\n")
	sb.WriteString("- Review container names, ports, bind mounts, named volumes and custom networks before using `--replace`.\n")
	sb.WriteString("- If this backup contains bind mounts, the target host must already have compatible host paths and permissions.\n\n")
	sb.WriteString("## Checksum verification\n\n")
	sb.WriteString("`dm restore` verifies `checksums.txt` when it is present before it touches Docker. A dry-run may still produce a plan when the file is absent; a confirmed restore requires it unless `--skip-checksum` is explicitly supplied. If verification fails, restore stops before loading images or creating resources. A checksum alone does not authenticate the backup source. Use `--skip-checksum` only after independently verifying the backup package content integrity.\n\n")
	sb.WriteString("## Signature verification\n\n")
	sb.WriteString("For a signed bundle, keep the trusted public key outside the backup and use `--trusted-public-key <public.pem>`. The Ed25519 signature over the exact checksum file authenticates the signer; the checksum entries then verify the bundle files.\n\n")
	sb.WriteString("## Restore\n\n")
	sb.WriteString("```bash\n")
	sb.WriteString("dm restore . # plan only; does not modify Docker\n")
	sb.WriteString("dm restore . --confirm\n")
	sb.WriteString("dm restore . --trusted-public-key /secure/trusted-public.pem --confirm\n")
	sb.WriteString("# or restore directly from the archive:\n")
	sb.WriteString("dm restore <backup>.tar.gz\n")
	sb.WriteString("```\n\n")
	sb.WriteString("## Containers\n\n")
	for _, entry := range manifest.Containers {
		location := "."
		if entry.Path != "" {
			location = entry.Path
		}
		line := "- `" + entry.ContainerName + "` from `" + location + "`"
		if entry.Image != "" {
			line += " image `" + entry.Image + "`"
		}
		sb.WriteString(line + "\n")
	}
	return writePrivateBackupFile(path, []byte(sb.String()), 0600)
}

func writeRestoreScript(path string) error {
	content := `#!/usr/bin/env sh
set -eu

DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)

if ! command -v dm >/dev/null 2>&1; then
  echo "Error: dm is not available in PATH. Install docker-manager on the target host first." >&2
  exit 127
fi

echo "docker-manager restore helper"
dm version || true
echo "Backup directory: $DIR"
echo "Prerequisite: Docker daemon must be reachable and the current user must be allowed to manage Docker resources."
echo "Safety: without --confirm this helper only prints a restore plan."
	if [ -f "$DIR/checksums.txt" ]; then
	  echo "Checksum: dm restore verifies checksums.txt when present. Confirmed restore requires it unless --skip-checksum is explicitly supplied; use that option only after independently verifying backup package content integrity."
	else
	  echo "Checksum: checksums.txt not found; planning is allowed, but --confirm will fail unless --skip-checksum is explicitly supplied."
fi
if [ -f "$DIR/checksums.txt.sig" ]; then
  echo "Signature: pass --trusted-public-key with a public key stored outside this backup to authenticate its source."
fi

dm restore "$DIR" "$@"
`
	if err := writePrivateBackupFile(path, []byte(content), 0700); err != nil {
		return err
	}
	return os.Chmod(path, 0700)
}

func currentSourcePlatform() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}

func valueOrUnknown(value string) string {
	if strings.TrimSpace(value) == "" {
		return "unknown"
	}
	return value
}

func resourceRefNames(refs []BackupResourceRef) string {
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		if ref.Name != "" {
			names = append(names, ref.Name)
		}
	}
	if len(names) == 0 {
		return "-"
	}
	sort.Strings(names)
	return strings.Join(names, ",")
}

func checksumPlanText(skip bool, checksumPath string) string {
	if skip {
		return "跳过 (--skip-checksum)"
	}
	if _, err := os.Stat(checksumPath); err == nil {
		return "已校验 checksums.txt"
	}
	return "未找到 checksums.txt；计划可生成，实际恢复默认拒绝"
}
