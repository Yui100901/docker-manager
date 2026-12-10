package diagnostics

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/diagnostics/policy"
	"github.com/Yui100901/docker-manager/sdk/engine"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/registry"
	moby "github.com/moby/moby/client"
)

// Options describes read-only diagnostics on a single caller-selected endpoint.
// A registry login takes place only if Registry explicitly supplies credentials.
// Raw logs, registry responses, Env, and labels are never retained in the report.
type Options struct {
	Location         string
	RestartThreshold int
	LogKeywords      []string
	LogTail          int
	MaxLogBytes      int64
	MaxTotalLogBytes int64
	Registry         *registry.AuthConfig
	FailOn           string
	Thresholds       []string
}

type Check struct {
	Kind       string `json:"kind"`
	ResourceID string `json:"resource_id,omitempty"`
	Failure    string `json:"failure,omitempty"`
}
type VolumeObservation struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Bytes  *int64 `json:"bytes,omitempty"`
}
type Report struct {
	Status     string              `json:"status"`
	Location   string              `json:"location"`
	Checks     []Check             `json:"checks"`
	Volumes    []VolumeObservation `json:"volumes,omitempty"`
	Ports      []PortMappingRef    `json:"ports,omitempty"`
	Evaluation *policy.Evaluation  `json:"evaluation"`
}

var metrics = []policy.MetricDefinition{{Name: "containers"}, {Name: "images"}, {Name: "networks"}, {Name: "volumes"}, {Name: "unhealthy"}, {Name: "restart_warnings"}, {Name: "public_bindings"}, {Name: "log_matches"}, {Name: "missing_evidence"}}

// Collect returns every completed observation, including a partial report when
// context is canceled. Counts from failed checks remain unknown to the caller.
func Collect(ctx context.Context, client *moby.Client, opts Options) (Report, error) {
	rpt := Report{Location: opts.Location}
	if client == nil {
		return rpt, errors.New("Docker client is required")
	}
	pol, err := policy.ParsePolicy(opts.FailOn, opts.Thresholds, metrics)
	if err != nil {
		return rpt, err
	}
	if opts.LogTail == 0 {
		opts.LogTail = 100
	}
	if opts.MaxLogBytes == 0 {
		opts.MaxLogBytes = 1 << 20
	}
	if opts.MaxTotalLogBytes == 0 {
		opts.MaxTotalLogBytes = 16 << 20
	}
	if opts.LogTail < 1 || opts.MaxLogBytes < 1 || opts.MaxLogBytes > 256<<20 || opts.MaxTotalLogBytes < 1 || opts.MaxTotalLogBytes > 4<<30 || opts.RestartThreshold < 0 {
		return rpt, errors.New("invalid diagnostic budget or restart threshold")
	}
	counts := make(map[string]uint64)
	var findings []policy.Finding
	addCheck := func(kind, id, failure string) {
		rpt.Checks = append(rpt.Checks, Check{kind, id, failure})
		if failure != "" {
			counts["missing_evidence"]++
		}
	}
	r := engine.Reader{Client: client}
	_, err = r.Ping(ctx)
	addCheck("ping", "", engine.Failure(err))
	_, err = r.ServerVersion(ctx)
	addCheck("version", "", engine.Failure(err))
	snap := engine.Inventory(ctx, client)
	addCheck("containers", "", snap.Containers.Failure)
	if snap.Containers.Failure == "" {
		counts["containers"] = uint64(len(snap.Containers.Items))
	}
	addCheck("images", "", snap.Images.Failure)
	if snap.Images.Failure == "" {
		counts["images"] = uint64(len(snap.Images.Items))
	}
	addCheck("networks", "", snap.Networks.Failure)
	if snap.Networks.Failure == "" {
		counts["networks"] = uint64(len(snap.Networks.Items))
	}
	addCheck("volumes", "", snap.Volumes.Failure)
	if snap.Volumes.Failure == "" {
		counts["volumes"] = uint64(len(snap.Volumes.Items))
	}
	var ports PortReport
	refs := map[string]int{}
	keywords := NormalizeKeywords(opts.LogKeywords)
	remaining := opts.MaxTotalLogBytes
	for _, c := range snap.Containers.Items {
		if ctx.Err() != nil {
			addCheck("inspect", c.ID, engine.Failure(ctx.Err()))
			continue
		}
		v, e := r.InspectContainer(ctx, c.ID)
		addCheck("inspect", c.ID, engine.Failure(e))
		mounts := c.Mounts
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		if e == nil {
			// Summary intentionally omits health fields. Preserve missing-state evidence.
			if v.State == nil {
				addCheck("state", c.ID, "missing")
			} else {
				health := ""
				streak := 0
				if v.State.Health != nil {
					health = string(v.State.Health.Status)
					streak = v.State.Health.FailingStreak
				}
				for _, issue := range StateIssues(name, string(v.State.Status), health, v.RestartCount, opts.RestartThreshold, streak, v.State.ExitCode, v.State.OOMKilled) {
					level := policy.LevelWarning
					if issue.Severity == "error" {
						level = policy.LevelError
					}
					findings = append(findings, policy.Finding{RuleID: "dm.health." + issue.Type, Level: level, Message: issue.Message, Resource: policy.ResourceRef{Kind: "container", Name: name, ID: c.ID}, Identity: issue.Type})
					switch issue.Type {
					case "unhealthy":
						counts["unhealthy"]++
					case "restart-count":
						counts["restart_warnings"]++
					}
				}
			}
			mounts = v.Mounts
			if len(keywords) > 0 {
				matched, used, fail := scanLogs(ctx, r, c.ID, v, opts.LogTail, keywords, min(opts.MaxLogBytes, remaining))
				remaining -= used
				addCheck("logs", c.ID, fail)
				if matched > 0 {
					counts["log_matches"] += uint64(matched)
					findings = append(findings, policy.Finding{RuleID: "dm.logs.keyword-match", Level: policy.LevelWarning, Message: fmt.Sprintf("%d matching log lines", matched), Resource: policy.ResourceRef{Kind: "container", Name: name, ID: c.ID}})
				}
			}
		}
		for _, m := range mounts {
			if m.Type == "volume" && m.Name != "" {
				refs[m.Name]++
			}
		}
		for _, p := range PortMappings(c, v, e == nil, name) {
			ports.Add(p)
		}
	}
	ports.CheckConflicts()
	rpt.Ports = ports.Ports
	for _, risk := range ports.Risks {
		if risk.Type == "public-bind" {
			counts["public_bindings"]++
		}
		level := policy.LevelWarning
		if risk.Type == "port-conflict" || risk.Type == "wildcard-overlap" {
			level = policy.LevelError
		}
		findings = append(findings, policy.Finding{RuleID: "dm.network." + risk.Type, Level: level, Message: risk.Message})
	}
	for _, vol := range snap.Volumes.Items {
		refCount := int64(-1)
		v := VolumeObservation{Name: vol.Name}
		if vol.UsageData != nil {
			refCount = vol.UsageData.RefCount
			if vol.UsageData.Size >= 0 {
				x := vol.UsageData.Size
				v.Bytes = &x
			}
		}
		v.Status = VolumeStatus(refs[vol.Name], refCount)
		if snap.Containers.Failure != "" && refCount < 0 {
			v.Status = "unknown"
		}
		rpt.Volumes = append(rpt.Volumes, v)
		resource := policy.ResourceRef{Kind: "volume", Name: v.Name}
		if v.Status == "unused" || v.Status == "suspected-unused" {
			findings = append(findings, policy.Finding{RuleID: "dm.volumes." + v.Status, Level: policy.LevelNote, Message: "Volume " + v.Name + " is " + v.Status, Resource: resource})
		}
		if v.Bytes == nil {
			findings = append(findings, policy.Finding{RuleID: "dm.volumes.unknown-size", Level: policy.LevelNote, Message: "Volume size is unknown", Resource: resource})
		}
	}
	if opts.Registry != nil {
		_, e := r.RegistryLogin(ctx, *opts.Registry)
		addCheck("registry-login", "", engine.Failure(e))
	}
	sort.Slice(rpt.Volumes, func(i, j int) bool { return rpt.Volumes[i].Name < rpt.Volumes[j].Name })
	rpt.Status = "ok"
	if counts["missing_evidence"] > 0 {
		rpt.Status = "partial"
	}
	if snap.Containers.Failure != "" && snap.Images.Failure != "" && snap.Networks.Failure != "" && snap.Volumes.Failure != "" {
		rpt.Status = "unavailable"
	}
	rpt.Evaluation = pol.Evaluate(policy.EvaluationInput{Command: "report all", DockerEndpoint: opts.Location, ExecutionSuccessful: counts["missing_evidence"] == 0, Findings: findings, Metrics: counts})
	return rpt, ctx.Err()
}

func scanLogs(ctx context.Context, r engine.Reader, id string, v container.InspectResponse, tail int, words []string, limit int64) (int, int64, string) {
	if limit < 1 {
		return 0, 0, "limit"
	}
	available := LogAvailability(v)
	if !available.Readable {
		return 0, 0, available.Status
	}
	stream, err := r.ContainerLogs(ctx, id, moby.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: strconv.Itoa(tail)})
	if err != nil {
		return 0, 0, engine.Failure(err)
	}
	defer stream.Close()
	b, err := io.ReadAll(io.LimitReader(stream, limit+1))
	used := min(int64(len(b)), limit)
	if err != nil {
		return 0, used, engine.Failure(err)
	}
	if int64(len(b)) > limit {
		return 0, used, "limit"
	}
	text := b
	if v.Config == nil {
		return 0, used, "missing"
	}
	if !v.Config.Tty {
		var buf bytes.Buffer
		for len(b) > 0 {
			if len(b) < 8 || (b[0] != 1 && b[0] != 2) || b[1] != 0 || b[2] != 0 || b[3] != 0 {
				return 0, used, "invalid-stream"
			}
			n := uint64(binary.BigEndian.Uint32(b[4:8]))
			if n > uint64(len(b)-8) {
				return 0, used, "truncated-stream"
			}
			buf.Write(b[8 : 8+n])
			b = b[8+n:]
		}
		text = buf.Bytes()
	}
	matches, err := MatchLogs(ctx, string(text), words, 0)
	return len(matches), used, engine.Failure(err)
}
