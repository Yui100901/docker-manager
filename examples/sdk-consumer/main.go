// A standalone consumer of the published SDK. No daemon is needed to replay
// inspect evidence captured from two endpoints.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/Yui100901/docker-manager/sdk/diff"
	"github.com/Yui100901/docker-manager/sdk/runconfig"
	"github.com/Yui100901/docker-manager/sdk/sensitive"
	"github.com/moby/moby/api/types/container"
)

//go:embed inspect.json
var example []byte

func render(ctx context.Context, input []byte, out io.Writer) error {
	var pair []container.InspectResponse
	if err := json.Unmarshal(input, &pair); err != nil {
		return err
	}
	if len(pair) != 2 {
		return fmt.Errorf("expected two container inspect records, got %d", len(pair))
	}
	reverse, err := runconfig.Normalize(ctx, pair[0], runconfig.Options{RedactProfile: "strict", PreserveVolumes: true})
	if err != nil {
		return err
	}
	changes, err := diff.Compare(pair[0].Name, pair[1].Name, pair[0], pair[1], diff.Options{RedactProfile: sensitive.ProfileStrict})
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(struct {
		Reverse runconfig.ParsedResult `json:"reverse"`
		Diff    diff.Report            `json:"diff"`
	}{reverse, changes})
}

func run() error {
	input := example
	switch len(os.Args) {
	case 1:
	case 2:
		var err error
		input, err = os.ReadFile(os.Args[1])
		if err != nil {
			return err
		}
	default:
		return fmt.Errorf("usage: sdk-consumer [inspect.json]")
	}
	return render(context.Background(), input, os.Stdout)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
