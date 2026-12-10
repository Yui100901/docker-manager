# Capturing Docker workloads

`bundle.Capture` accepts a Moby client for one source Engine, a list of exact container names or IDs, an output path and capture options. A single selection produces a single-container format v1 archive. Multiple selections produce one merged manifest. The result is the path to the published archive or its first committed part.

```go
entry, err := bundle.Capture(ctx, sourceClient, []string{"orders", "worker"}, destination,
    bundle.CaptureOptions{
        MaxBytes: 8 << 30,
        PackOptions: bundle.PackOptions{
            Passphrase: passphrase,
            SigningKey: signingKey,
            SplitSize: 512 << 20,
        },
    })
if err != nil {
    return err
}
archive, err := bundle.Open(ctx, entry, bundle.OpenOptions{
    Passphrase: passphrase,
    TrustedKey: publicKey,
})
if err != nil {
    return err
}
defer archive.Close()
plan, err := restore.Preview(ctx, restore.NewEngine(targetClient), archive,
    restore.Options{Source: entry, Endpoint: targetDisplayName})
```

Capture includes the full container inspect, Compose configuration, image archive, custom network definitions and named volume metadata. Set `OmitImages` when the receiving Engine already has the required images. Format v1 carries no volume file data. The restore preview labels volumes as metadata-only.

`MaxBytes` limits the combined uncompressed files staged by capture. `StagingDir` selects the parent of its private temporary directory. Packing verifies and stages its own snapshot, and signed or encrypted archives use the same publication protocol as `bundle.Pack`. Inspect and Compose files can contain environment variables and credentials. Supply encryption and signing keys according to the receiving environment’s policy.

The [interoperability matrix](../../integration/bundleinterop/README.md) covers the historical CLI, the current CLI and the public SDK.

When restoring between Docker image stores, the receiving daemon may assign a different local image ID. Restore verifies the archived platform configuration digest before creating a container and records the receiving daemon's identity. A volume receipt records observed metadata and its creation time when available. A metadata match does not attest to the original volume contents.
