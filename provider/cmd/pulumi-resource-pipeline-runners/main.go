// Command pulumi-resource-pipeline-runners is the pipeline-runners provider plugin. Pulumi starts it by
// name; it serves the provider over gRPC on the port it prints, and exits when the engine is done
// with it.
package main

import (
	"context"
	"fmt"
	"os"

	pipelinerunners "github.com/antimatter-studios/pulumi-pipeline-runners/provider"
)

func main() {
	if err := pipelinerunners.Provider().Run(context.Background(), pipelinerunners.Name, pipelinerunners.Version); err != nil {
		fmt.Fprintf(os.Stderr, "error: %s\n", err)
		os.Exit(1)
	}
}
