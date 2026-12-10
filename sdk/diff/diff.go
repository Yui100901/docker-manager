// Package diff compares meaningful runtime configuration from Docker container inspect responses.
package diff

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"sync"

	"github.com/Yui100901/docker-manager/sdk/sensitive"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
)

// Inspector reads a single Docker endpoint. Its methods must support concurrent reads.
type Inspector interface {
	InspectContainer(context.Context, string) (container.InspectResponse, error)
}

// Options labels the report and selects the output redaction policy.
// With an empty profile, values are visible as they are in the original inspect.
type Options struct {
	Endpoint      string
	RedactProfile sensitive.Profile
}

// Report identifies additions, removals and changes ordered by path.
type Report struct {
	DockerEndpoint string  `json:"docker_endpoint"`
	LeftName       string  `json:"left_name"`
	RightName      string  `json:"right_name"`
	Added          []Entry `json:"added,omitempty"`
	Removed        []Entry `json:"removed,omitempty"`
	Changed        []Entry `json:"changed,omitempty"`
}

// Entry holds a canonical JSON value for each side present at Path.
type Entry struct {
	Path  string `json:"path"`
	Left  string `json:"left,omitempty"`
	Right string `json:"right,omitempty"`
}

// Inspect reads the two snapshots from the supplied endpoint. A failed read cancels the other.
func Inspect(ctx context.Context, client Inspector, leftName, rightName string, opts Options) (Report, error) {
	profile, err := sensitive.NormalizeProfile(string(opts.RedactProfile), false)
	if err != nil {
		return Report{}, err
	}
	if client == nil {
		return Report{}, fmt.Errorf("missing container inspector")
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	var inspects [2]container.InspectResponse
	for i, name := range []string{leftName, rightName} {
		wg.Go(func() {
			snapshot, err := client.InspectContainer(ctx, name)
			if err != nil {
				cancel(fmt.Errorf("inspect %s: %w", name, err))
				return
			}
			inspects[i] = snapshot
		})
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return Report{}, err
	}
	return compare(leftName, rightName, inspects[0], inspects[1], opts.Endpoint, profile), nil
}

// Compare returns sorted changes in container configuration from two inspect snapshots.
// It does not mutate the supplied snapshots.
func Compare(leftName, rightName string, left, right container.InspectResponse, opts Options) (Report, error) {
	profile, err := sensitive.NormalizeProfile(string(opts.RedactProfile), false)
	if err != nil {
		return Report{}, err
	}
	return compare(leftName, rightName, left, right, opts.Endpoint, profile), nil
}

func compare(leftName, rightName string, left, right container.InspectResponse, endpoint string, profile sensitive.Profile) Report {
	leftFields := inspectComparableFields(left, profile)
	rightFields := inspectComparableFields(right, profile)
	report := Report{DockerEndpoint: endpoint, LeftName: leftName, RightName: rightName}

	seen := map[string]bool{}
	for path, leftValue := range leftFields {
		seen[path] = true
		rightValue, ok := rightFields[path]
		if !ok {
			report.Removed = append(report.Removed, Entry{Path: path, Left: leftValue})
			continue
		}
		if leftValue != rightValue {
			report.Changed = append(report.Changed, Entry{Path: path, Left: leftValue, Right: rightValue})
		}
	}
	for path, rightValue := range rightFields {
		if seen[path] {
			continue
		}
		report.Added = append(report.Added, Entry{Path: path, Right: rightValue})
	}
	sortInspectDiffEntries(report.Added)
	sortInspectDiffEntries(report.Removed)
	sortInspectDiffEntries(report.Changed)
	return report
}

func inspectComparableFields(info container.InspectResponse, redactProfile sensitive.Profile) map[string]string {
	fields := map[string]string{}
	add := func(path string, value interface{}) {
		if redactProfile != "none" {
			value = redactInspectDiffValue(value, redactProfile)
		}
		fields[path] = inspectDiffValue(value)
	}

	if info.Config != nil {
		cfg := info.Config
		add("config.image", cfg.Image)
		add("config.user", cfg.User)
		add("config.working_dir", cfg.WorkingDir)
		add("config.hostname", cfg.Hostname)
		add("config.domainname", cfg.Domainname)
		add("config.cmd", []string(cfg.Cmd))
		add("config.entrypoint", []string(cfg.Entrypoint))
		add("config.healthcheck", comparableHealthcheck(cfg.Healthcheck))
		add("config.env", envMap(cfg.Env, redactProfile))
		add("config.labels", cfg.Labels)
		add("config.exposed_ports", cfg.ExposedPorts)
		add("config.tty", cfg.Tty)
		add("config.open_stdin", cfg.OpenStdin)
		add("config.stop_signal", cfg.StopSignal)
	}

	if info.HostConfig != nil {
		host := info.HostConfig
		add("host.restart_policy", host.RestartPolicy)
		add("host.network_mode", host.NetworkMode)
		add("host.privileged", host.Privileged)
		add("host.auto_remove", host.AutoRemove)
		add("host.publish_all_ports", host.PublishAllPorts)
		add("host.port_bindings", host.PortBindings)
		add("host.binds", sortedStrings(host.Binds))
		add("host.dns", sortedNetIPAddrs(host.DNS))
		add("host.dns_search", sortedStrings(host.DNSSearch))
		add("host.extra_hosts", sortedStrings(host.ExtraHosts))
		add("host.cap_add", sortedStrings([]string(host.CapAdd)))
		add("host.cap_drop", sortedStrings([]string(host.CapDrop)))
		add("host.security_opt", sortedStrings(host.SecurityOpt))
		add("host.devices", host.Devices)
		add("host.ulimits", host.Ulimits)
		add("host.log_config", comparableLogConfig(host.LogConfig))
		add("host.memory", host.Memory)
		add("host.memory_reservation", host.MemoryReservation)
		add("host.memory_swap", host.MemorySwap)
		add("host.nano_cpus", host.NanoCPUs)
		add("host.cpu_shares", host.CPUShares)
		add("host.cpu_quota", host.CPUQuota)
		add("host.cpu_period", host.CPUPeriod)
		add("host.cpuset_cpus", host.CpusetCpus)
		add("host.shm_size", host.ShmSize)
		add("host.readonly_rootfs", host.ReadonlyRootfs)
		add("host.tmpfs", host.Tmpfs)
		add("host.sysctls", host.Sysctls)
		add("host.runtime", host.Runtime)
		add("host.ipc_mode", host.IpcMode)
		add("host.pid_mode", host.PidMode)
		add("host.userns_mode", host.UsernsMode)
	}

	add("mounts", comparableMounts(info.Mounts))
	if info.NetworkSettings != nil {
		add("networks", comparableNetworks(info.NetworkSettings.Networks))
	}
	return fields
}

func redactInspectDiffValue(value interface{}, profile sensitive.Profile) interface{} {
	switch v := value.(type) {
	case nil:
		return nil
	case string:
		return sensitive.RedactText(v, profile)
	case []string:
		return sensitive.RedactStringSlice(v, profile)
	case map[string]string:
		return sensitive.RedactStringMap(v, profile)
	case map[string]interface{}:
		result := make(map[string]interface{}, len(v))
		for key, item := range v {
			if sensitive.IsSensitiveKey(key, profile) {
				result[key] = sensitive.RedactedValue
			} else {
				result[key] = redactInspectDiffValue(item, profile)
			}
		}
		return result
	case []interface{}:
		result := make([]interface{}, len(v))
		for i, item := range v {
			result[i] = redactInspectDiffValue(item, profile)
		}
		return result
	case []map[string]interface{}:
		result := make([]map[string]interface{}, len(v))
		for i, item := range v {
			result[i] = redactInspectDiffValue(item, profile).(map[string]interface{})
		}
		return result
	default:
		return value
	}
}

func comparableHealthcheck(health *container.HealthConfig) map[string]interface{} {
	if health == nil {
		return nil
	}
	return map[string]interface{}{
		"test":         append([]string(nil), health.Test...),
		"interval":     health.Interval,
		"timeout":      health.Timeout,
		"start_period": health.StartPeriod,
		"retries":      health.Retries,
	}
}

func comparableLogConfig(config container.LogConfig) map[string]interface{} {
	if len(config.Config) == 0 {
		config.Config = nil
	}
	return map[string]interface{}{
		"type":   config.Type,
		"config": config.Config,
	}
}

func comparableMounts(mounts []container.MountPoint) []map[string]interface{} {
	result := make([]map[string]interface{}, 0, len(mounts))
	for _, mount := range mounts {
		result = append(result, map[string]interface{}{
			"type":        mount.Type,
			"name":        mount.Name,
			"source":      mount.Source,
			"destination": mount.Destination,
			"driver":      mount.Driver,
			"mode":        mount.Mode,
			"rw":          mount.RW,
			"propagation": mount.Propagation,
		})
	}
	sort.Slice(result, func(i, j int) bool {
		return fmt.Sprint(result[i]["destination"]) < fmt.Sprint(result[j]["destination"])
	})
	return result
}

func comparableNetworks(networks map[string]*network.EndpointSettings) map[string]interface{} {
	result := map[string]interface{}{}
	for name, endpoint := range networks {
		if endpoint == nil {
			result[name] = nil
			continue
		}
		result[name] = map[string]interface{}{
			"ip_address":  endpoint.IPAddress,
			"ipam_config": endpoint.IPAMConfig,
			"links":       sortedStrings(endpoint.Links),
			"aliases":     sortedStrings(endpoint.Aliases),
			"mac_address": endpoint.MacAddress,
			"driver_opts": endpoint.DriverOpts,
		}
	}
	return result
}

func envMap(envs []string, redactProfile sensitive.Profile) map[string]string {
	result := map[string]string{}
	for _, env := range envs {
		key, value, found := strings.Cut(env, "=")
		if !found {
			result[env] = ""
			continue
		}
		if redactProfile != "none" && sensitive.IsSensitiveKey(key, redactProfile) {
			value = sensitive.RedactedValue
		} else if redactProfile != "none" {
			value = sensitive.RedactText(value, redactProfile)
		}
		result[key] = value
	}
	return result
}

func inspectDiffValue(value interface{}) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return fmt.Sprint(value)
	}
	return strings.TrimSpace(buf.String())
}

func sortedStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	result := append([]string(nil), items...)
	sort.Strings(result)
	return result
}

func sortedNetIPAddrs(items []netip.Addr) []string {
	if len(items) == 0 {
		return nil
	}
	result := make([]string, 0, len(items))
	for _, item := range items {
		if item.IsValid() {
			result = append(result, item.String())
		}
	}
	sort.Strings(result)
	return result
}

func sortInspectDiffEntries(entries []Entry) {
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
}
