// Command nri-runner-swap is the NRI plugin that gives every container of a pod annotated with
// runners.antimatter.studios/swap-per-container that many bytes of swap (see package nriswap). It
// registers with the node's containerd over its NRI socket, and reconnects whenever containerd
// restarts.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"os/signal"
	"syscall"
	"time"

	"github.com/containerd/nri/pkg/api"
	"github.com/containerd/nri/pkg/stub"

	"github.com/antimatter-studios/pulumi-pipeline-runners/provider/nriswap"
)

// retry is how long to wait before connecting again after containerd closed the connection or
// could not be reached.
const retry = 2 * time.Second

type logger struct{}

func (logger) Infof(format string, args ...any) { log.Printf("info: "+format, args...) }
func (logger) Warnf(format string, args ...any) { log.Printf("warning: "+format, args...) }

func main() {
	socket := flag.String("socket", api.DefaultSocketPath, "containerd's NRI socket")
	name := flag.String("name", "runner-swap", "the plugin's name, as containerd logs it")
	// Late, so the swap is set after any other plugin's resource changes.
	idx := flag.String("idx", "90", "the plugin's index: two digits, the order containerd calls plugins in")
	flag.Parse()
	log.SetFlags(log.LstdFlags | log.LUTC)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	plugin := &nriswap.Plugin{Log: logger{}}
	for {
		s, err := stub.New(plugin, stub.WithSocketPath(*socket), stub.WithPluginName(*name), stub.WithPluginIdx(*idx))
		if err != nil {
			log.Fatalf("error: creating the plugin: %v", err)
		}
		err = s.Run(ctx)
		if ctx.Err() != nil {
			log.Printf("info: stopping")
			return
		}
		if err == nil {
			err = errors.New("connection closed")
		}
		log.Printf("warning: NRI connection to %s ended: %v; reconnecting in %s", *socket, err, retry)
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}
