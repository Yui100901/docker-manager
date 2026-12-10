package restore

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/Yui100901/docker-manager/sdk/bundle"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	oci "github.com/opencontainers/image-spec/specs-go/v1"
)

func executeEntry(ctx context.Context, svc Engine, backupDir string, entry bundle.Container, expectedTargets map[string]string, opts Options) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	entryDir := backupDir
	if entry.Path != "" {
		var err error
		entryDir, err = bundle.Path(backupDir, entry.Path)
		if err != nil {
			return err
		}
	}
	inspect, err := bundle.ReadContainer(entryDir, entry)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	targetName, err := TargetName(entry, inspect, opts)
	if err != nil {
		return err
	}
	unsafeConfig, err := EntryRisks(entryDir, entry, inspect)
	if err != nil {
		return err
	}
	if !opts.DryRun && len(unsafeConfig) > 0 && !opts.AllowUnsafeHostConfig {
		return fmt.Errorf("container %s contains unsafe restore configuration: %s; inspect the dry-run plan and use --allow-dangerous-config only for a trusted backup", targetName, strings.Join(unsafeConfig, "; "))
	}

	exists, err := svc.ContainerExists(ctx, targetName)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if exists && !opts.Replace {
		if !opts.DryRun {
			return fmt.Errorf("container %s already exists; use --replace to overwrite", targetName)
		}
	}
	expectedID, tracked := expectedTargets[targetName]
	if !tracked {
		return fmt.Errorf("missing reviewed identity for %s", targetName)
	}
	{
		if expectedID == "" && exists {
			return fmt.Errorf("container %s appeared after restore preflight; refusing to replace an unreviewed target", targetName)
		}
		if expectedID != "" && !exists {
			return fmt.Errorf("container %s disappeared after restore preflight", targetName)
		}
		if exists {
			actual, err := svc.InspectContainer(ctx, targetName)
			if err != nil {
				return fmt.Errorf("reinspect container %s after restore preflight: %w", targetName, err)
			}
			if actualID := restoreContainerIdentity(actual, targetName); actualID != expectedID {
				return fmt.Errorf("container %s changed after restore preflight: expected %s, found %s", targetName, expectedID, actualID)
			}
		}
	}

	want, reviewed := opts.imageExpectations[targetName]
	if !reviewed {
		return fmt.Errorf("missing reviewed image identity for %s", targetName)
	}
	imageRef := inspect.Config.Image
	localID, imageExists, err := want.resolve(ctx, svc, imageRef)
	if err != nil {
		return err
	}
	if entry.ImageArchive != "" {
		if err := ctx.Err(); err != nil {
			return err
		}
		imagePath, err := bundle.Path(entryDir, entry.ImageArchive)
		if err != nil {
			return err
		}
		item := Item{Kind: "image", Name: inspect.Config.Image, Step: "load", ID: inspect.Image, ImageProof: want.proof}
		if err := opts.write(ctx, item); err != nil {
			return err
		}
		loaded, err := loadImage(ctx, svc, imagePath, opts.Output)
		if err != nil {
			return fmt.Errorf("load image archive %s: %w", imagePath, err)
		}
		var lookup string
		localID, lookup, err = want.loaded(ctx, svc, imageRef, loaded)
		if err != nil {
			return fmt.Errorf("verify loaded image %s: %w", imageRef, err)
		}
		imageExists = true
		if lookup != imageRef {
			item.ImageLookup = lookup
		}
		if localID != "" {
			item.ID = localID
		}
		item.Outcome = Committed
		if err := opts.write(ctx, item); err != nil {
			return err
		}
	}

	if !imageExists {
		return fmt.Errorf("required image %s is missing", imageRef)
	}
	if localID != "" {
		config := *inspect.Config
		config.Image = localID
		inspect.Config = &config
	}
	if want.proof != nil {
		inspect.ImageManifestDescriptor = &oci.Descriptor{Platform: &want.proof.Platform}
	}
	for _, ref := range entry.Networks {
		if err := ctx.Err(); err != nil {
			return err
		}
		netMeta, err := bundle.ReadNetwork(entryDir, ref)
		if err != nil {
			return err
		}
		item := Item{Kind: "network", Name: ref.Name, Step: "ensure", Fingerprint: fingerprint(effectiveNetworkDefinition(newRestoreNetworkFingerprint(netMeta)))}
		if err := opts.write(ctx, item); err != nil {
			return err
		}
		if err := svc.CreateNetwork(ctx, netMeta); err != nil {
			return fmt.Errorf("restore network %s: %w", ref.Name, err)
		}
		actual, readErr := svc.InspectNetwork(ctx, ref.Name)
		if readErr != nil {
			return readErr
		}
		if !restoredNetworkMatchesCreateRequest(netMeta, actual) {
			return fmt.Errorf("%w: restored network %s changed before recording its identity", ErrConflict, ref.Name)
		}
		item.Fingerprint = fingerprint(effectiveNetworkDefinition(newRestoreNetworkFingerprint(actual)))
		item.ID = actual.ID
		item.Outcome = Committed
		if err := opts.write(ctx, item); err != nil {
			return err
		}
	}

	for _, ref := range entry.Volumes {
		if err := ctx.Err(); err != nil {
			return err
		}
		volMeta, err := bundle.ReadVolume(entryDir, ref)
		if err != nil {
			return err
		}
		item := Item{Kind: "volume", Name: ref.Name, Step: "ensure", Fingerprint: fingerprint(newRestoreVolumeFingerprint(volMeta))}
		if err := opts.write(ctx, item); err != nil {
			return err
		}
		if err := svc.CreateVolume(ctx, volMeta); err != nil {
			return fmt.Errorf("restore volume %s: %w", ref.Name, err)
		}
		actual, readErr := svc.InspectVolume(ctx, ref.Name)
		if readErr != nil {
			return readErr
		}
		item.Fingerprint = fingerprint(newRestoreVolumeFingerprint(actual))
		item.ID = actual.Name
		item.VolumeCreatedAt = actual.CreatedAt
		item.Outcome = Committed
		if err := opts.write(ctx, item); err != nil {
			return err
		}
	}

	id, err := CreateCandidate(ctx, svc, inspect, targetName, exists, expectedTargets[targetName], opts)
	if err != nil {
		return err
	}
	opts.logf("Restore container summary: container=%s id=%s started=%v", targetName, id, !opts.NoStart)
	return nil
}

func PortBindings(inspect container.InspectResponse) []string {
	if inspect.HostConfig == nil || len(inspect.HostConfig.PortBindings) == 0 {
		return nil
	}
	var ports []string
	for port, bindings := range inspect.HostConfig.PortBindings {
		portText := port.String()
		if len(bindings) == 0 {
			ports = append(ports, portText)
			continue
		}
		for _, binding := range bindings {
			host := "0.0.0.0"
			if binding.HostIP.IsValid() {
				host = binding.HostIP.String()
			}
			if host == "" {
				host = "0.0.0.0"
			}
			if binding.HostPort == "" {
				ports = append(ports, fmt.Sprintf("%s->%s", host, portText))
				continue
			}
			ports = append(ports, fmt.Sprintf("%s:%s->%s", host, binding.HostPort, portText))
		}
	}
	sort.Strings(ports)
	return ports
}

func restoreNetworkingConfig(inspect container.InspectResponse) *network.NetworkingConfig {
	if inspect.NetworkSettings == nil || len(inspect.NetworkSettings.Networks) == 0 {
		return nil
	}
	endpoints := make(map[string]*network.EndpointSettings)
	for name, settings := range inspect.NetworkSettings.Networks {
		if settings == nil {
			continue
		}
		endpoints[name] = &network.EndpointSettings{
			IPAMConfig: settings.IPAMConfig,
			Links:      settings.Links,
			Aliases:    settings.Aliases,
			MacAddress: settings.MacAddress,
			DriverOpts: settings.DriverOpts,
			GwPriority: settings.GwPriority,
		}
	}
	if len(endpoints) == 0 {
		return nil
	}
	return &network.NetworkingConfig{EndpointsConfig: endpoints}
}
