package engine

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/api/types/registry"
	"github.com/moby/moby/api/types/volume"
	moby "github.com/moby/moby/client"
)

// Reader is tied to exactly one client. Construct a new reader when the owner
// rotates credentials, changes daemon identity, or selects another endpoint.
type Reader struct{ Client *moby.Client }

func (r Reader) ListContainers(ctx context.Context, all bool) ([]container.Summary, error) {
	res, err := r.Client.ContainerList(ctx, moby.ContainerListOptions{All: all})
	return res.Items, err
}
func (r Reader) InspectContainer(ctx context.Context, id string) (container.InspectResponse, error) {
	res, err := r.Client.ContainerInspect(ctx, id, moby.ContainerInspectOptions{})
	return res.Container, err
}
func (r Reader) ListImages(ctx context.Context) ([]image.Summary, error) {
	res, err := r.Client.ImageList(ctx, moby.ImageListOptions{All: true})
	return res.Items, err
}
func (r Reader) ListNetworks(ctx context.Context) ([]network.Summary, error) {
	res, err := r.Client.NetworkList(ctx, moby.NetworkListOptions{})
	return res.Items, err
}
func (r Reader) InspectNetwork(ctx context.Context, name string) (network.Inspect, error) {
	res, err := r.Client.NetworkInspect(ctx, name, moby.NetworkInspectOptions{})
	return res.Network, err
}
func (r Reader) ListVolumes(ctx context.Context) (volume.ListResponse, error) {
	res, err := r.Client.VolumeList(ctx, moby.VolumeListOptions{})
	return volume.ListResponse{Volumes: res.Items, Warnings: res.Warnings}, err
}
func (r Reader) ContainerLogs(ctx context.Context, id string, opts moby.ContainerLogsOptions) (io.ReadCloser, error) {
	return r.Client.ContainerLogs(ctx, id, opts)
}
func (r Reader) Ping(ctx context.Context) (moby.PingResult, error) {
	return r.Client.Ping(ctx, moby.PingOptions{NegotiateAPIVersion: true})
}
func (r Reader) ServerVersion(ctx context.Context) (moby.ServerVersionResult, error) {
	return r.Client.ServerVersion(ctx, moby.ServerVersionOptions{})
}
func (r Reader) RegistryLogin(ctx context.Context, a registry.AuthConfig) (registry.AuthResponse, error) {
	v, err := r.Client.RegistryLogin(ctx, moby.RegistryLoginOptions{Username: a.Username, Password: a.Password, ServerAddress: a.ServerAddress, IdentityToken: a.IdentityToken, RegistryToken: a.RegistryToken})
	return v.Auth, err
}

type Section[T any] struct {
	Items []T `json:"items,omitempty"`
	// Failure is a safe category. Raw Engine error text can contain credentials.
	Failure string `json:"failure,omitempty"`
}
type Snapshot struct {
	Images     Section[image.Summary]
	Containers Section[container.Summary]
	Networks   Section[network.Summary]
	Volumes    Section[volume.Volume]
}

func Failure(err error) string {
	var ne net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()):
		return "timeout"
	case cerrdefs.IsPermissionDenied(err) || cerrdefs.IsUnauthorized(err):
		return "denied"
	case cerrdefs.IsNotFound(err):
		return "missing"
	default:
		return "unavailable"
	}
}

// Inventory only lists resources. It does not inspect containers, read logs,
// start helper containers, or discard successful sections when another fails.
func Inventory(ctx context.Context, cli *moby.Client) Snapshot {
	r := Reader{cli}
	var snapshot Snapshot
	var wg sync.WaitGroup
	wg.Go(func() { items, err := r.ListImages(ctx); snapshot.Images = Section[image.Summary]{items, Failure(err)} })
	wg.Go(func() {
		items, err := r.ListContainers(ctx, true)
		snapshot.Containers = Section[container.Summary]{items, Failure(err)}
	})
	wg.Go(func() {
		items, err := r.ListNetworks(ctx)
		snapshot.Networks = Section[network.Summary]{items, Failure(err)}
	})
	wg.Go(func() {
		items, err := r.ListVolumes(ctx)
		snapshot.Volumes = Section[volume.Volume]{items.Volumes, Failure(err)}
	})
	wg.Wait()
	return snapshot
}
