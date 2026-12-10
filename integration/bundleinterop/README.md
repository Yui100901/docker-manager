# Offline media interoperability

The live test starts a Docker application and sidecar on one Engine and restores their backups on a second Engine with an empty image store. The source has a published port, a labeled user-defined bridge, and a labeled named volume containing a marker file.

| Writer | Media | Reader | Check |
| --- | --- | --- | --- |
| CLI at `0eab55e3` | Format v1, single-container tar.gz | Current SDK and CLI | Compare restore plans with the target untouched, including image import, network creation, volume metadata and port bindings. Restore the historical archive with the current CLI and verify the running container. |
| Current SDK Capture | Format v1 captured directly from the source Engine, checksummed, Ed25519-signed, encrypted, split | Historical CLI, current CLI and SDK | Read the committed first part and compare plans. Apply through the SDK and reconcile the result by resource identity. |
| Current CLI | Format v1, merged and signed, encrypted, split | Current SDK and CLI | Compare both container plans. Apply through the CLI and inspect both restored containers. |

The SDK also captures the app and sidecar together with image export disabled and verifies both manifest entries.

Both restore paths compare the SHA-256 digests of the image configs exported from the source and target containers, including their ordered layer diff IDs. They also check the network and volume labels, and the service process. The target volume starts empty. A dm format v1 backup describes volume metadata and carries no volume file contents.

The matrix exercises a missing part, a damaged part, an untrusted signer, a wrong passphrase, an expanded-size limit and an occupied container name. The failed requests must leave the receiving Engine's inventory intact. A separate interruption at the container creation boundary checks recovery against an unrelated container occupying the candidate name.

The [GitHub Actions workflow](../../.github/workflows/sdk-bundles.yml) builds both CLI binaries and runs the SDK consumer from a newly initialized external Go module. Release builds resolve the SDK tag pinned in the CLI’s go.mod. For an upstream pull request with pending SDK changes, the workflow first resolves the public Go module at that commit so the change can be tested before tagging. In both cases the CLI and external consumer use the same module version with Go workspaces disabled and verify that no local replacement is active.

VeyOps application manifests, artifact retention, volume payload archives and the mapping between platform resource IDs and Docker daemon IDs require additional acceptance in VeyOps. They are outside the dm format v1 interoperability matrix.
