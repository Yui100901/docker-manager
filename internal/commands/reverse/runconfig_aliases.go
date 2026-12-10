package reverse

import (
	"github.com/Yui100901/docker-manager/sdk/runconfig"

	"github.com/moby/moby/api/types/container"
)

type ContainerSpec = runconfig.ContainerSpec
type PortBindingSpec = runconfig.PortBindingSpec
type UlimitSpec = runconfig.UlimitSpec
type ParsedResult = runconfig.ParsedResult
type ComposeFile = runconfig.ComposeFile
type ComposeService = runconfig.ComposeService
type ComposeLogging = runconfig.ComposeLogging
type CommandFormatter struct{}

func (CommandFormatter) Format(spec *ContainerSpec, opts ReverseOptions) []string {
	args, i := (runconfig.CommandFormatter{}).Format(spec, opts.sdkOptions())
	return insertCommandMarker(args, i)
}

type ComposeFormatter = runconfig.ComposeFormatter
type Parser = runconfig.Parser

const CommandSplitMarker = "--__SPLIT__"

func insertCommandMarker(command []string, at int) []string {
	marked := make([]string, 0, len(command)+1)
	marked = append(marked, command[:at]...)
	marked = append(marked, CommandSplitMarker)
	return append(marked, command[at:]...)
}

func NewParser(ci container.InspectResponse, opts ReverseOptions) *Parser {
	return runconfig.NewParser(ci, opts.sdkOptions())
}

func mergePortRanges(bindings []PortBindingSpec) []string {
	return runconfig.MergePortRanges(bindings)
}
