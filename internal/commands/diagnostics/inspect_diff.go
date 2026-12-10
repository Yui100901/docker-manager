package diagnostics

import (
	"context"
	"fmt"
	"io"
	"sort"

	"docker-manager/internal/commandflags"
	"docker-manager/internal/completion"
	"docker-manager/internal/docker"
	"docker-manager/internal/parallel"
	rpt "docker-manager/internal/report"
	"docker-manager/internal/runcontrol"

	"github.com/Yui100901/docker-manager/sdk/diff"
	"github.com/moby/moby/api/types/container"
	mobyclient "github.com/moby/moby/client"
	"github.com/spf13/cobra"
)

type inspectDiffDockerService = diff.Inspector

var newInspectDiffDockerService = func() (inspectDiffDockerService, error) {
	cli, err := docker.NewMobyClient()
	if err != nil {
		return nil, err
	}
	return &dockerInspectDiffService{cli: cli}, nil
}

type dockerInspectDiffService struct {
	cli *mobyclient.Client
}

type InspectDiffOptions struct {
	RedactSecrets bool
	RedactProfile string
	commandflags.FormatOptions
}

// The report renderer derives Markdown and HTML titles from the CLI type name.
type InspectDiffReport diff.Report
type InspectDiffEntry = diff.Entry

func NewInspectDiffCommand() *cobra.Command {
	opts := InspectDiffOptions{}
	cmd := &cobra.Command{
		Use:   "diff <containerA> <containerB>",
		Short: "对比两个容器的关键配置差异",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, err := normalizeRedactProfile(opts.RedactProfile, opts.RedactSecrets); err != nil {
				return err
			}
			report, err := runInspectDiff(cmd.Context(), args[0], args[1], opts)
			if err != nil {
				return fmt.Errorf("对比容器 inspect 失败: %w", err)
			}
			return rpt.Print(cmd.OutOrStdout(), opts.Format, report, func(w io.Writer) {
				printInspectDiffReport(w, report)
			})
		},
		ValidArgsFunction: completion.LocalContainers,
	}
	commandflags.AddRedactFlags(cmd, &opts.RedactSecrets, &opts.RedactProfile, "脱敏 env/label/cmd/entrypoint/healthcheck/log config 等字段中的疑似敏感信息，便于分享输出")
	commandflags.AddReportFormatFlag(cmd, &opts.Format)
	return cmd
}

func runInspectDiff(ctx context.Context, leftName, rightName string, opts InspectDiffOptions) (InspectDiffReport, error) {
	profile, err := normalizeRedactProfile(opts.RedactProfile, opts.RedactSecrets)
	if err != nil {
		return InspectDiffReport{}, err
	}
	svc, err := newInspectDiffDockerService()
	if err != nil {
		return InspectDiffReport{}, err
	}
	names := []string{leftName, rightName}
	if err := runcontrol.CheckItems(ctx, "container", len(names)); err != nil {
		return InspectDiffReport{}, err
	}
	inspects := make([]container.InspectResponse, len(names))
	if err := parallel.ForEachIndexErr(ctx, len(names), len(names), func(ctx context.Context, i int) error {
		inspect, err := svc.InspectContainer(ctx, names[i])
		if err != nil {
			return fmt.Errorf("inspect %s: %w", names[i], err)
		}
		inspects[i] = inspect
		return nil
	}); err != nil {
		return InspectDiffReport{}, err
	}
	report, err := diff.Compare(leftName, rightName, inspects[0], inspects[1], diff.Options{
		Endpoint:      docker.Endpoint(),
		RedactProfile: profile,
	})
	return InspectDiffReport(report), err
}

func sortedStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	result := append([]string(nil), items...)
	sort.Strings(result)
	return result
}

func printInspectDiffReport(w io.Writer, report InspectDiffReport) {
	total := len(report.Added) + len(report.Removed) + len(report.Changed)
	fmt.Fprintf(w, "容器 inspect 差异: %s -> %s\n", report.LeftName, report.RightName)
	printDockerEndpoint(w, report.DockerEndpoint)
	fmt.Fprintf(w, "摘要: 变更=%d 新增=%d 删除=%d 总计=%d\n\n", len(report.Changed), len(report.Added), len(report.Removed), total)
	if total == 0 {
		fmt.Fprintln(w, "未发现可对比差异。")
		return
	}
	printInspectDiffSection(w, "变更", report.Changed, true)
	printInspectDiffSection(w, "右侧新增", report.Added, false)
	printInspectDiffSection(w, "右侧删除", report.Removed, false)
}

func printInspectDiffSection(w io.Writer, title string, entries []InspectDiffEntry, changed bool) {
	if len(entries) == 0 {
		return
	}
	fmt.Fprintf(w, "%s:\n", title)
	for _, entry := range entries {
		fmt.Fprintf(w, "  - %s\n", entry.Path)
		if changed {
			fmt.Fprintf(w, "      左侧: %s\n", entry.Left)
			fmt.Fprintf(w, "      右侧: %s\n", entry.Right)
		} else if entry.Right != "" {
			fmt.Fprintf(w, "      值: %s\n", entry.Right)
		} else {
			fmt.Fprintf(w, "      值: %s\n", entry.Left)
		}
	}
	fmt.Fprintln(w)
}

func (s *dockerInspectDiffService) InspectContainer(ctx context.Context, name string) (container.InspectResponse, error) {
	result, err := s.cli.ContainerInspect(ctx, name, mobyclient.ContainerInspectOptions{})
	if err != nil {
		return container.InspectResponse{}, err
	}
	return result.Container, nil
}
