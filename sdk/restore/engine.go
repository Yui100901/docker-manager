package restore

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Yui100901/docker-manager/sdk/images"
	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/volume"
	mobyclient "github.com/moby/moby/client"
)

const (
	restoreResourceVerifyTimeout  = 3 * time.Second
	restoreResourceVerifyInterval = 100 * time.Millisecond
)

func (s *MobyEngine) ListContainers(ctx context.Context, all bool) ([]container.Summary, error) {
	result, err := s.cli.ContainerList(ctx, mobyclient.ContainerListOptions{All: all})
	if err != nil {
		return nil, err
	}
	return result.Items, nil
}

func (s *MobyEngine) InspectContainer(ctx context.Context, name string) (container.InspectResponse, error) {
	result, err := s.cli.ContainerInspect(ctx, name, mobyclient.ContainerInspectOptions{})
	if err != nil {
		return container.InspectResponse{}, err
	}
	return result.Container, nil
}

func (s *MobyEngine) LoadImage(ctx context.Context, inputFile string, output io.Writer) error {
	_, err := s.LoadImageReceipt(ctx, inputFile, output)
	return err
}

// LoadImageReceipt preserves the ID/refs returned for untagged image archives.
func (s *MobyEngine) LoadImageReceipt(ctx context.Context, inputFile string, output io.Writer) (images.Receipt, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if output == nil {
		output = io.Discard
	}
	file, err := os.Open(inputFile)
	if err != nil {
		return images.Receipt{}, err
	}
	defer file.Close()

	receipt, err := (images.Engine{Client: s.cli}).Load(ctx, file, output)
	if err != nil {
		// Restore historically prefixes asynchronous daemon errors with "image load".
		if msg, ok := strings.CutPrefix(err.Error(), "docker load failed: "); ok {
			return receipt, fmt.Errorf("docker image load failed: %s", msg)
		}
	}
	return receipt, err
}

func CopyLoadStream(ctx context.Context, dst io.Writer, src io.Reader) error {
	if ctx == nil {
		ctx = context.Background()
	}
	_, err := images.ConsumeProgress(ctx, "image load", dst, src)
	return err
}

func (s *MobyEngine) ImageExists(ctx context.Context, ref string) (bool, error) {
	if ref == "" {
		return false, nil
	}
	_, err := s.cli.ImageInspect(ctx, ref)
	if err == nil {
		return true, nil
	}
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	return false, err
}

func (s *MobyEngine) InspectNetwork(ctx context.Context, name string) (network.Inspect, error) {
	result, err := s.cli.NetworkInspect(ctx, name, mobyclient.NetworkInspectOptions{})
	if err != nil {
		return network.Inspect{}, err
	}
	return result.Network, nil
}

func (s *MobyEngine) CreateNetwork(ctx context.Context, inspect network.Inspect) error {
	if isBuiltinNetwork(inspect.Name) {
		return nil
	}
	if result, err := s.cli.NetworkInspect(ctx, inspect.Name, mobyclient.NetworkInspectOptions{}); err == nil {
		actual := result.Network
		if !restoreNetworkFingerprintsEqual(newRestoreNetworkFingerprint(inspect), newRestoreNetworkFingerprint(actual)) {
			return fmt.Errorf("existing network %s differs from the restore definition", inspect.Name)
		}

		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return err
	}

	fingerprint := newRestoreNetworkFingerprint(inspect)
	createIPAM := restoreNetworkCreateIPAM(inspect.IPAM)
	enableIPv4 := fingerprint.EnableIPv4
	enableIPv6 := fingerprint.EnableIPv6
	createOptions := mobyclient.NetworkCreateOptions{
		Driver:     inspect.Driver,
		Scope:      fingerprint.Scope,
		EnableIPv4: &enableIPv4,
		EnableIPv6: &enableIPv6,
		IPAM:       &createIPAM,
		Internal:   inspect.Internal,
		Attachable: inspect.Attachable,
		Ingress:    inspect.Ingress,
		ConfigOnly: inspect.ConfigOnly,
		Options:    fingerprint.Options,
		Labels:     fingerprint.Labels,
	}
	if inspect.ConfigFrom.Network != "" {
		createOptions.ConfigFrom = inspect.ConfigFrom.Network
	}
	created, err := s.cli.NetworkCreate(ctx, inspect.Name, createOptions)
	if err != nil {
		return err
	}
	verifyCtx, cancel := context.WithTimeout(ctx, restoreResourceVerifyTimeout)
	defer cancel()
	var differences []string
	err = waitForRestoredResource(
		verifyCtx,
		"network",
		inspect.Name,
		restoreResourceVerifyInterval,
		func(ctx context.Context) (network.Inspect, error) { return s.InspectNetwork(ctx, inspect.Name) },
		func(actual network.Inspect) bool {
			if created.ID == "" || actual.ID != created.ID {
				differences = []string{"network ID differs from create response"}
				return false
			}
			if restoredNetworkMatchesCreateRequest(inspect, actual) {
				return true
			}
			differences = compareRestoreNetwork(inspect, actual)
			return false
		},
	)
	if err != nil && len(differences) > 0 {
		return fmt.Errorf("%w (%s)", err, strings.Join(differences, ", "))
	}
	return err
}

func (s *MobyEngine) InspectVolume(ctx context.Context, name string) (volume.Volume, error) {
	result, err := s.cli.VolumeInspect(ctx, name, mobyclient.VolumeInspectOptions{})
	if err != nil {
		return volume.Volume{}, err
	}
	return result.Volume, nil
}

func (s *MobyEngine) CreateVolume(ctx context.Context, vol volume.Volume) error {
	if result, err := s.cli.VolumeInspect(ctx, vol.Name, mobyclient.VolumeInspectOptions{}); err == nil {
		actual := result.Volume
		if !restoreVolumeFingerprintsEqual(newRestoreVolumeFingerprint(vol), newRestoreVolumeFingerprint(actual)) {
			return fmt.Errorf("existing volume %s differs from the restore definition", vol.Name)
		}

		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return err
	}

	if _, err := s.cli.VolumeCreate(ctx, mobyclient.VolumeCreateOptions{
		Name:       vol.Name,
		Driver:     vol.Driver,
		DriverOpts: vol.Options,
		Labels:     vol.Labels,
	}); err != nil {
		return err
	}
	verifyCtx, cancel := context.WithTimeout(ctx, restoreResourceVerifyTimeout)
	defer cancel()
	return waitForRestoredResource(
		verifyCtx,
		"volume",
		vol.Name,
		restoreResourceVerifyInterval,
		func(ctx context.Context) (volume.Volume, error) { return s.InspectVolume(ctx, vol.Name) },
		func(actual volume.Volume) bool { return restoredVolumeMatchesCreateRequest(vol, actual) },
	)
}

func waitForRestoredResource[T any](ctx context.Context, kind, name string, interval time.Duration, inspect func(context.Context) (T, error), matches func(T) bool) error {
	if interval <= 0 {
		interval = time.Millisecond
	}
	lastStatus := "resource was not visible"
	for {
		actual, err := inspect(ctx)
		switch {
		case err == nil && matches(actual):
			return nil
		case err == nil:
			lastStatus = "definition still differs from the create request"
		case cerrdefs.IsNotFound(err):
			lastStatus = "resource was not visible"
		default:
			return fmt.Errorf("inspect restored %s %s: %w", kind, name, err)
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("verify restored %s %s: %s: %w", kind, name, lastStatus, ctx.Err())
		case <-timer.C:
		}
	}
}

func (s *MobyEngine) ContainerExists(ctx context.Context, name string) (bool, error) {
	_, err := s.cli.ContainerInspect(ctx, name, mobyclient.ContainerInspectOptions{})
	if err == nil {
		return true, nil
	}
	if cerrdefs.IsNotFound(err) {
		return false, nil
	}
	return false, err
}

func (s *MobyEngine) RemoveContainer(ctx context.Context, name string) error {
	_, err := s.cli.ContainerRemove(ctx, name, mobyclient.ContainerRemoveOptions{Force: true, RemoveVolumes: false})
	return err
}

func (s *MobyEngine) StopContainer(ctx context.Context, id string) error {
	_, err := s.cli.ContainerStop(ctx, id, mobyclient.ContainerStopOptions{})
	return err
}

func (s *MobyEngine) RenameContainer(ctx context.Context, id, name string) error {
	_, err := s.cli.ContainerRename(ctx, id, mobyclient.ContainerRenameOptions{NewName: name})
	return err
}

func (s *MobyEngine) CreateContainer(ctx context.Context, inspect container.InspectResponse, name string) (string, error) {
	networkingConfig := restoreNetworkingConfig(inspect)
	opts := mobyclient.ContainerCreateOptions{
		Config:           inspect.Config,
		HostConfig:       inspect.HostConfig,
		NetworkingConfig: networkingConfig,
		Name:             name,
	}
	if desc := inspect.ImageManifestDescriptor; desc != nil {
		opts.Platform = desc.Platform
	}
	resp, err := s.cli.ContainerCreate(ctx, opts)
	return resp.ID, err
}

func (s *MobyEngine) StartContainer(ctx context.Context, id string) error {
	_, err := s.cli.ContainerStart(ctx, id, mobyclient.ContainerStartOptions{})
	return err
}

func (s *MobyEngine) WaitContainerReady(ctx context.Context, id string, requireHealthy bool) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		inspect, err := s.InspectContainer(ctx, id)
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

type MobyEngine struct{ cli *mobyclient.Client }

func NewEngine(c *mobyclient.Client) *MobyEngine { return &MobyEngine{cli: c} }

// DaemonID returns the Engine's persistent identifier, independent of transport addresses.
func (e *MobyEngine) DaemonID(ctx context.Context) (string, error) {
	r, err := e.cli.Info(ctx, mobyclient.InfoOptions{})
	if err != nil {
		return "", err
	}
	if r.Info.ID == "" {
		return "", fmt.Errorf("daemon reported no Docker identity")
	}
	return r.Info.ID, nil
}
