package rerun

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
)

// MobyEngine adapts an already configured official Docker client. The caller
// retains ownership of its transport, authentication and lifecycle.
type MobyEngine struct{ client *client.Client }

func NewEngine(c *client.Client) *MobyEngine { return &MobyEngine{client: c} }
func (e *MobyEngine) InspectContext(ctx context.Context, id string) (container.InspectResponse, error) {
	r, err := e.client.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	return r.Container, err
}
func (e *MobyEngine) StopContext(ctx context.Context, id string) error {
	_, err := e.client.ContainerStop(ctx, id, client.ContainerStopOptions{})
	return err
}
func (e *MobyEngine) StartContext(ctx context.Context, id string) error {
	_, err := e.client.ContainerStart(ctx, id, client.ContainerStartOptions{})
	return err
}
func (e *MobyEngine) RenameContext(ctx context.Context, id, name string) error {
	_, err := e.client.ContainerRename(ctx, id, client.ContainerRenameOptions{NewName: name})
	return err
}
func (e *MobyEngine) RemoveContext(ctx context.Context, id string, force, removeVolumes bool) error {
	_, err := e.client.ContainerRemove(ctx, id, client.ContainerRemoveOptions{Force: force, RemoveVolumes: removeVolumes})
	return err
}

func (e *MobyEngine) CreateFromInspectContext(ctx context.Context, info container.InspectResponse, name string) (string, error) {
	if info.Config == nil || info.HostConfig == nil {
		return "", errors.New("incomplete source configuration")
	}
	config := *info.Config
	// Pin the actual local image whenever the daemon supplies its ID. A tag
	// may have moved since the original container was created.
	if info.Image != "" {
		config.Image = info.Image
	}
	host := *info.HostConfig
	host.Mounts = slices.Clone(host.Mounts)
	host.Binds = slices.Clone(host.Binds)
	for _, m := range info.Mounts {
		if m.Type != mount.TypeVolume {
			continue
		}
		if m.Name == "" || m.Destination == "" {
			return "", errors.New("volume has no stable name or target")
		}
		// Do not allow Engine's create call to silently provision a missing volume.
		if _, err := e.client.VolumeInspect(ctx, m.Name, client.VolumeInspectOptions{}); err != nil {
			return "", fmt.Errorf("verify volume %s: %w", m.Name, err)
		}
		present := false
		for i, existing := range host.Mounts {
			if existing.Target == m.Destination {
				if existing.Type != mount.TypeVolume || existing.Source != "" && existing.Source != m.Name {
					return "", fmt.Errorf("source volume changed for %s", m.Destination)
				}
				host.Mounts[i].Source = m.Name
				present = true
				break
			}
		}
		for i, b := range host.Binds {
			// Binds may contain Windows drive letters in source or target.
			if b == m.Destination || strings.HasPrefix(b, m.Destination+":") {
				host.Binds[i] = m.Name + ":" + b
				present = true
				break
			}
			if strings.HasPrefix(b, m.Name+":"+m.Destination) && (b == m.Name+":"+m.Destination || strings.HasPrefix(b, m.Name+":"+m.Destination+":")) {
				present = true
				break
			}
		}
		if !present && len(host.VolumesFrom) == 0 {
			host.Mounts = append(host.Mounts, mount.Mount{Type: mount.TypeVolume, Target: m.Destination, Source: m.Name, ReadOnly: !m.RW})
		}
	}
	nc := &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{}}
	if info.NetworkSettings != nil {
		for networkName, ep := range info.NetworkSettings.Networks {
			if ep == nil {
				return "", fmt.Errorf("missing configuration for network %s", networkName)
			}
			netRef := ep.NetworkID
			if netRef == "" {
				netRef = networkName
			}
			netInfo, err := e.client.NetworkInspect(ctx, netRef, client.NetworkInspectOptions{})
			if err != nil {
				return "", fmt.Errorf("verify network %s: %w", netRef, err)
			}
			id := netInfo.Network.ID
			if id == "" || netInfo.Network.Name != networkName || ep.NetworkID != "" && id != ep.NetworkID {
				return "", fmt.Errorf("network identity changed for %s", networkName)
			}
			// Pass the exact network ID. Runtime IP/endpoint IDs are assigned by Engine.
			nc.EndpointsConfig[networkName] = &network.EndpointSettings{NetworkID: id, IPAMConfig: ep.IPAMConfig.Copy(), Links: slices.Clone(ep.Links), Aliases: slices.Clone(ep.Aliases), DriverOpts: maps.Clone(ep.DriverOpts), GwPriority: ep.GwPriority}
		}
	}
	res, err := e.client.ContainerCreate(ctx, client.ContainerCreateOptions{Config: &config, HostConfig: &host, NetworkingConfig: nc, Name: name})
	return res.ID, err
}
func (e *MobyEngine) WaitReadyContext(ctx context.Context, containerID string, requireHealthy bool) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		inspect, err := e.InspectContext(ctx, containerID)
		if err != nil {
			return err
		}
		if inspect.State == nil || !inspect.State.Running {
			status := "unknown"
			if inspect.State != nil {
				status = string(inspect.State.Status)
			}
			return fmt.Errorf("container is not running after start (status=%s)", status)
		}
		if !requireHealthy {
			return nil
		}
		if inspect.State.Health != nil {
			switch inspect.State.Health.Status {
			case container.Healthy:
				return nil
			case container.Unhealthy:
				return fmt.Errorf("container healthcheck reported unhealthy")
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for container readiness: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (e *MobyEngine) DaemonID(ctx context.Context) (string, error) {
	r, err := e.client.Info(ctx, client.InfoOptions{})
	return r.Info.ID, err
}
