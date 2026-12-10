package reverse

import (
	"context"
	"fmt"
	"io"
	"log"
	"time"

	"docker-manager/internal/audit"
	"docker-manager/internal/commandflags"
	"docker-manager/internal/completion"
	"docker-manager/internal/docker"
	"docker-manager/internal/runcontrol"

	"github.com/Yui100901/docker-manager/sdk/rerun"

	"github.com/spf13/cobra"
)

const defaultRerunReadyTimeout = 30 * time.Second

type RerunCommandDefaults struct {
	ReadyTimeout time.Duration
}

func NewRerunCommand() *cobra.Command {
	return NewRerunCommandWithDefaults(nil)
}

func NewRerunCommandWithDefaults(defaults func() RerunCommandDefaults) *cobra.Command {
	var (
		dryRun       bool
		confirm      bool
		running      bool
		filters      []string
		readyTimeout = defaultRerunReadyTimeout
	)

	cmd := &cobra.Command{
		Use:   "rerun [container-filter...]",
		Short: "基于 Docker inspect 停止、删除并重建容器",
		RunE: func(cmd *cobra.Command, args []string) error {
			effectiveReadyTimeout := readyTimeout
			if !cmd.Flags().Changed("ready-timeout") && defaults != nil {
				if value := defaults().ReadyTimeout; value > 0 {
					effectiveReadyTimeout = value
				}
			}
			if effectiveReadyTimeout <= 0 {
				return fmt.Errorf("--ready-timeout 必须大于 0")
			}
			if len(args) == 0 && len(filters) == 0 && !running {
				return fmt.Errorf("rerun 是破坏性操作，必须提供容器名称/筛选条件，或显式使用 --running")
			}
			if !dryRun && !confirm {
				return fmt.Errorf("%s；如确认执行，请添加 --confirm；如仅审计，请使用 --dry-run", destructiveDockerMessage("rerun 会停止、删除并重建容器"))
			}
			targetFilters := append(append([]string(nil), filters...), args...)
			ctx := cmd.Context()
			targets, err := resolveReverseContainerTargetsContext(ctx, targetFilters, running)
			if err != nil {
				return err
			}
			backupDir := inspectBackupDir(time.Now())
			if !dryRun {
				if err := authorizeRerunMutations(ctx, targets, backupDir, confirm); err != nil {
					return fmt.Errorf("审计授权失败，未执行 rerun: %w", err)
				}
			}
			if !dryRun {
				printDestructiveDockerTarget(cmd.OutOrStdout())
			}
			return rerunContainers(ctx, targets, rerunOptions{
				DryRun:       dryRun,
				ReadyTimeout: effectiveReadyTimeout,
				Output:       cmd.OutOrStdout(),
				BackupDir:    backupDir,
			})
		},
		ValidArgsFunction: completion.LocalContainers,
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "仅打印将要执行的重建动作，不修改 Docker")
	cmd.Flags().BoolVar(&confirm, "confirm", false, "确认执行停止、删除并重建容器操作")
	cmd.Flags().DurationVar(&readyTimeout, "ready-timeout", defaultRerunReadyTimeout, "候选容器等待 running/healthy 的最长时间")
	commandflags.AddContainerFilterFlags(cmd, &running, &filters, "仅筛选正在运行的容器")
	return cmd
}

func authorizeRerunMutations(ctx context.Context, targets []string, backupDir string, confirm bool) error {
	session := audit.FromContext(ctx)
	if session == nil {
		return nil
	}
	fileCandidates := make([]audit.CandidateInput, 0, len(targets))
	dockerCandidates := make([]audit.CandidateInput, 0, len(targets))
	for _, target := range targets {
		backupPath := inspectBackupPath(backupDir, target)
		fileCandidates = append(fileCandidates, audit.CandidateInput{Kind: "file", Action: "write", Identifier: backupPath, Display: backupPath})
		dockerCandidates = append(dockerCandidates, audit.CandidateInput{Kind: "container", Action: "rerun", Identifier: target, Display: target})
	}
	if _, err := session.AuthorizeMutation(ctx, audit.MutationRequest{
		Scope:        audit.MutationFilesystem,
		Confirmation: audit.Confirmation{Provided: true, Mechanism: "rerun-inspect-backup"},
		Candidates:   fileCandidates,
	}); err != nil {
		return err
	}
	_, err := session.AuthorizeMutation(ctx, audit.MutationRequest{
		Scope:        audit.MutationDockerPersistent,
		Confirmation: audit.Confirmation{Required: true, Provided: confirm, Mechanism: "--confirm"},
		Candidates:   dockerCandidates,
	})
	return err
}

func destructiveDockerMessage(action string) string {
	if docker.IsRemoteEndpoint() {
		return fmt.Sprintf("%s；目标 Docker: %s", action, docker.Endpoint())
	}
	return action
}

func printDestructiveDockerTarget(w io.Writer) {
	if docker.IsRemoteEndpoint() {
		fmt.Fprintf(w, "Target Docker: %s\n", docker.Endpoint())
	}
}

type rerunOptions struct {
	DryRun       bool
	ReadyTimeout time.Duration
	Output       io.Writer
	Service      rerunDockerService
	BackupDir    string
}

type rerunDockerService = rerun.Engine

func rerunContainers(ctx context.Context, names []string, opts rerunOptions) error {
	output := opts.Output
	if output == nil {
		output = io.Discard
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := runcontrol.CheckItems(ctx, "container", len(names)); err != nil {
		return err
	}
	service := opts.Service
	if service == nil {
		if err := ensureContainerManager(); err != nil {
			return err
		}
		service = containerManager
	}
	var firstErr error
	backupDir := opts.BackupDir
	if backupDir == "" {
		backupDir = inspectBackupDir(time.Now())
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if opts.DryRun {
			fmt.Fprintf(output, "Dry run: backup inspect for %s to %s\n", name, inspectBackupPath(backupDir, name))
			fmt.Fprintf(output, "Dry run: stage %s under a rollback name, validate a candidate, then commit or roll back\n", name)
			continue
		}
		backupPath, err := backupContainerInspectContext(ctx, name, backupDir)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("备份容器 %s inspect 失败: %w", name, err)
			}
			continue
		}
		fmt.Fprintf(output, "Backup inspect %s to %s\n", name, backupPath)

		containerID, err := safelyRerunContainer(ctx, service, name, opts.ReadyTimeout)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("重建容器 %s 失败: %w", name, err)
			}
			continue
		}
		fmt.Fprintf(output, "Recreate container %s id %s\n", name, containerID)
	}
	return firstErr
}

func safelyRerunContainer(ctx context.Context, svc rerunDockerService, name string, readyTimeout time.Duration) (string, error) {
	plan, err := rerun.Prepare(ctx, svc, name)
	if err != nil {
		return "", err
	}
	receipt, err := rerun.Apply(ctx, svc, plan, rerun.Options{ReadyTimeout: readyTimeout, Warnf: log.Printf})
	if receipt.Outcome == rerun.Committed || receipt.Phase == rerun.Cleanup {
		return receipt.CandidateID, err
	}
	return "", err
}
