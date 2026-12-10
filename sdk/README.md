# docker-manager SDK

`github.com/Yui100901/docker-manager/sdk` is a Go module used independently of
the `dm` binary. Callers supply the endpoint or previously collected inspect
records, a context, and the redaction policy for the result.

- `runconfig` reconstructs command arguments and Compose configuration from container inspect data.
- `diff` compares inspect records and identifies added, removed, and changed fields.
- `sensitive` applies an explicit redaction profile. Select `strict` when sharing configuration outside its original audience.

- `engine` constructs a client for one selected Docker endpoint, including caller-supplied dialers and TLS. Inventory reads container, image, volume and network metadata.
- `diagnostics` collects health, port bindings, log evidence, registry and volume findings. Reports carry partial failures. Reading a volume's contents through a helper container is an explicit probe.

- `images` resolves exact registry platforms, verifies layer digests, resumes downloads and streams archives to an explicitly selected Engine. Batch transfer records each image separately, including the target identity.

- `rerun` previews container replacements, preserves the running or stopped state and records each step. Use the receipt and the same daemon to reconcile an interrupted request or roll back a replacement.

- `prune` previews resource identities, references and protection decisions before deletion. Use `PreviewScope`, narrow the returned plan with `Select`, then use `Apply` on the original Engine after confirmation. The receipt distinguishes deleted, refused, failed and unknown outcomes.

- [`bundle`](bundle/README.md) captures one or more containers, opens historical archives and verifies signed, encrypted or split media. Docker volumes are stored as metadata.
- `restore` previews conflicts and resource mappings, applies a reviewed plan to its original daemon and records per-step identities for reconciliation after interruption.

The [standalone example](../examples/sdk-consumer) reads a pair of inspect
records, exports a redacted configuration, and compares the two records. In
that example directory run `GOWORK=off go run .` to use the bundled fixture,
or `GOWORK=off go run . inspect.json` with a captured pair.

The first SDK release extracts the inspect parser, reverse configuration,
inspect comparison and redaction rules from `internal/runconfig`,
`internal/commands/{reverse,diagnostics}`, and `internal/sensitive` at
[`0eab55e`](https://github.com/Yui100901/docker-manager/tree/0eab55e3dfd3c168d3c79c78f260f7af1c3c94d4).
The CLI supplies its configured defaults and renders the reports. Library
callers select their own policy. SDK releases use the `sdk/vX.Y.Z` tag
namespace. See [LICENSE](LICENSE) for the MIT license.
