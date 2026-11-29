package nriswap_test

// These tests run the plugin against NRI's own runtime side (pkg/adaptation, what containerd embeds)
// over a real unix socket, apply the result to an OCI spec the way containerd does (NRI's
// runtime-tools generator), and work out what runc then writes to memory.swap.max with runc's own
// conversion (opencontainers/cgroups, which runc vendors; see runc_linux_test.go).

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	nri "github.com/containerd/nri/pkg/adaptation"
	"github.com/containerd/nri/pkg/api"
	nrigen "github.com/containerd/nri/pkg/runtime-tools/generate"
	"github.com/containerd/nri/pkg/stub"
	rspec "github.com/opencontainers/runtime-spec/specs-go"
	rgen "github.com/opencontainers/runtime-tools/generate"

	"github.com/antimatter-studios/pulumi-pipeline-runners/provider/nriswap"
)

const (
	gib          = int64(1) << 30
	limitedSwap  = "319815680" // the kubelet's LimitedSwap share for a 128Mi request on the Ryzen
	oneGiB       = "1073741824"
	pluginName   = "runner-swap"
	pluginIndex  = "90"
	runtimeName  = "containerd"
	runtimeVer   = "v2.3.2"
	syncDeadline = 10 * time.Second
)

type quiet struct{}

func (quiet) Infof(string, ...any) {}
func (quiet) Warnf(string, ...any) {}

// metrics tells the test when the runtime has added the plugin to its list.
type metrics struct{ count chan int }

func (metrics) RecordPluginInvocation(string, string, error)                               {}
func (metrics) RecordPluginLatency(string, string, time.Duration)                          {}
func (metrics) RecordPluginAdjustments(string, string, *api.ContainerAdjustment, int, int) {}
func (m metrics) UpdatePluginCount(n int) {
	select {
	case m.count <- n:
	default:
	}
}

// runtime is NRI's runtime side with the pods and containers it reports to a plugin at sync.
type runtime struct {
	*nri.Adaptation
	socket  string
	metrics metrics

	mu      sync.Mutex
	pods    []*api.PodSandbox
	ctrs    []*api.Container
	synced  []*api.ContainerUpdate
	applied []*api.ContainerUpdate
}

func newRuntime(t *testing.T, pods []*api.PodSandbox, ctrs []*api.Container) *runtime {
	t.Helper()
	// A short directory: a unix socket path has a 104-byte limit on macOS.
	dir, err := os.MkdirTemp("/tmp", "nriswap-")
	if err != nil {
		dir = t.TempDir()
	} else {
		t.Cleanup(func() { os.RemoveAll(dir) })
	}
	r := &runtime{socket: filepath.Join(dir, "nri.sock"), metrics: metrics{count: make(chan int, 16)}, pods: pods, ctrs: ctrs}
	sync := func(ctx context.Context, cb nri.SyncCB) error {
		r.mu.Lock()
		pods, ctrs := r.pods, r.ctrs
		r.mu.Unlock()
		updates, err := cb(ctx, pods, ctrs)
		r.mu.Lock()
		r.synced = updates
		r.mu.Unlock()
		return err
	}
	update := func(_ context.Context, u []*api.ContainerUpdate) ([]*api.ContainerUpdate, error) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.applied = append(r.applied, u...)
		return nil, nil
	}
	r.Adaptation, err = nri.New(runtimeName, runtimeVer, sync, update,
		nri.WithSocketPath(r.socket),
		nri.WithPluginPath(filepath.Join(dir, "plugins")),
		nri.WithPluginConfigPath(filepath.Join(dir, "conf.d")),
		nri.WithMetrics(r.metrics),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Stop)
	return r
}

// connect registers a plugin over the socket and waits until the runtime calls it.
func (r *runtime) connect(t *testing.T, plugin any) stub.Stub {
	t.Helper()
	s, err := stub.New(plugin, stub.WithSocketPath(r.socket), stub.WithPluginName(pluginName), stub.WithPluginIdx(pluginIndex))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Stop)
	deadline := time.After(syncDeadline)
	for {
		select {
		case n := <-r.metrics.count:
			if n == 1 {
				return s
			}
		case <-deadline:
			t.Fatal("the plugin never synchronized")
		}
	}
}

// spec is a container's OCI resources as containerd's CRI writes them from the kubelet's CRI
// request: memory.limit and memory.swap the limit (no swap from the OCI fields), and the kubelet's
// memory.swap.max as a unified resource.
func spec(limit int64, kubelet string) *rspec.Spec {
	mem := &rspec.LinuxMemory{}
	if limit != 0 {
		mem.Limit, mem.Swap = &limit, &limit
	}
	return &rspec.Spec{Linux: &rspec.Linux{Resources: &rspec.LinuxResources{
		Memory:  mem,
		Unified: map[string]string{"memory.swap.max": kubelet},
	}}}
}

// runcSwapMax is the memory.swap.max runc leaves in the container's cgroup for these resources: it
// writes the OCI fields first (fs2.setMemory, through cgroups.ConvertMemorySwapToCgroupV2Value; the
// systemd driver orders its properties the same way), then every unified key (fs2.setUnified).
func runcSwapMax(t *testing.T, r *rspec.LinuxResources) string {
	t.Helper()
	var limit, swap int64
	if r.Memory != nil {
		if r.Memory.Limit != nil {
			limit = *r.Memory.Limit
		}
		if r.Memory.Swap != nil {
			swap = *r.Memory.Swap
		}
	}
	v, err := convertMemorySwapToCgroupV2Value(swap, limit)
	if err != nil {
		t.Fatalf("runc would refuse the container: %v", err)
	}
	written := "max (untouched)"
	switch {
	case v == -1:
		written = "max"
	case v > 0:
		written = strconv.FormatInt(v, 10)
	case swap > 0:
		written = "0" // memory and memory+swap equal: no swap
	}
	if u, ok := r.Unified["memory.swap.max"]; ok {
		written = u
	}
	return written
}

func runnerPod(annotations map[string]string) *api.PodSandbox {
	return &api.PodSandbox{Id: "pod-1", Name: "ryzen-runner-abcde", Namespace: "arc-runners-ryzen", Uid: "u1", Annotations: annotations}
}

func container(id string, s *rspec.Spec) *api.Container {
	return &api.Container{
		Id: id, PodSandboxId: "pod-1", Name: "runner", State: api.ContainerState_CONTAINER_CREATED,
		Linux: &api.LinuxContainer{Resources: api.FromOCILinuxResources(s.Linux.Resources, nil)},
	}
}

// create runs a CreateContainer through the runtime and applies its adjustment to the spec as
// containerd does.
func create(t *testing.T, r *runtime, pod *api.PodSandbox, s *rspec.Spec) {
	t.Helper()
	rpl, err := r.CreateContainer(context.Background(), &api.CreateContainerRequest{Pod: pod, Container: container("ctr-1", s)})
	if err != nil {
		t.Fatalf("CreateContainer failed, so the container would not start: %v", err)
	}
	g := rgen.NewFromSpec(s)
	if err := nrigen.SpecGenerator(&g).Adjust(rpl.GetAdjust()); err != nil {
		t.Fatal(err)
	}
}

func TestEveryContainerOfAnAnnotatedPodGetsTheSwap(t *testing.T) {
	r := newRuntime(t, nil, nil)
	r.connect(t, &nriswap.Plugin{Log: quiet{}})
	annotated := runnerPod(map[string]string{nriswap.Annotation: oneGiB})
	for _, tc := range []struct {
		name    string
		pod     *api.PodSandbox
		limit   int64
		kubelet string
		want    string
	}{
		// The Ryzen's runner: the pod-level 4Gi limit as the container's memory.max.
		{"runner with the pod's 4Gi limit", annotated, 4 * gib, limitedSwap, oneGiB},
		{"no memory limit", annotated, 0, limitedSwap, oneGiB},
		{"kubelet NoSwap", annotated, 4 * gib, "0", oneGiB},
		{"annotation 0 turns swap off", runnerPod(map[string]string{nriswap.Annotation: "0"}), 4 * gib, limitedSwap, "0"},
		// House services keep the kubelet's value.
		{"unannotated pod", runnerPod(nil), 4 * gib, limitedSwap, limitedSwap},
		{"malformed annotation", runnerPod(map[string]string{nriswap.Annotation: "1Gi"}), 4 * gib, limitedSwap, limitedSwap},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := spec(tc.limit, tc.kubelet)
			create(t, r, tc.pod, s)
			if got := runcSwapMax(t, s.Linux.Resources); got != tc.want {
				t.Fatalf("memory.swap.max = %s, want %s", got, tc.want)
			}
			// The memory limit and the OCI swap field stay the kubelet's.
			if m := s.Linux.Resources.Memory; tc.limit != 0 && (*m.Limit != tc.limit || *m.Swap != tc.limit) {
				t.Fatalf("memory = %d/%d, want %d/%d", *m.Limit, *m.Swap, tc.limit, tc.limit)
			}
		})
	}
}

func TestAResizeKeepsTheSwap(t *testing.T) {
	r := newRuntime(t, nil, nil)
	r.connect(t, &nriswap.Plugin{Log: quiet{}})
	limit := 6 * gib
	for _, tc := range []struct {
		name string
		pod  *api.PodSandbox
		want string
	}{
		{"annotated", runnerPod(map[string]string{nriswap.Annotation: oneGiB}), oneGiB},
		{"unannotated", runnerPod(nil), "479723520"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The kubelet's update after a resize: the new limit, and its swap share for the new request.
			req := &api.LinuxResources{Memory: &api.LinuxMemory{Limit: api.Int64(&limit)}, Unified: map[string]string{"memory.swap.max": "479723520"}}
			rpl, err := r.UpdateContainer(context.Background(), &api.UpdateContainerRequest{Pod: tc.pod, Container: container("ctr-1", spec(4*gib, limitedSwap)), LinuxResources: req})
			if err != nil {
				t.Fatalf("UpdateContainer failed: %v", err)
			}
			var got *api.LinuxResources
			for _, u := range rpl.GetUpdate() {
				if u.GetContainerId() == "ctr-1" {
					got = u.GetLinux().GetResources()
				}
			}
			if got == nil {
				got = req
			}
			if v := got.GetUnified()["memory.swap.max"]; v != tc.want {
				t.Fatalf("memory.swap.max = %s, want %s", v, tc.want)
			}
			if l := got.GetMemory().GetLimit().GetValue(); l != limit {
				t.Fatalf("memory limit = %d, want the resize's %d", l, limit)
			}
		})
	}
}

func TestContainersThatAlreadyRunGetTheSwapWhenThePluginStarts(t *testing.T) {
	pods := []*api.PodSandbox{
		runnerPod(map[string]string{nriswap.Annotation: oneGiB}),
		{Id: "pod-2", Name: "coredns", Namespace: "kube-system"},
	}
	runner := container("runner-1", spec(4*gib, limitedSwap))
	runner.State = api.ContainerState_CONTAINER_RUNNING
	dns := container("dns-1", spec(4*gib, "0"))
	dns.PodSandboxId, dns.State = "pod-2", api.ContainerState_CONTAINER_RUNNING
	r := newRuntime(t, pods, []*api.Container{runner, dns})
	r.connect(t, &nriswap.Plugin{Log: quiet{}})
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.synced) != 1 || r.synced[0].GetContainerId() != "runner-1" || r.synced[0].GetLinux().GetResources().GetUnified()["memory.swap.max"] != oneGiB {
		t.Fatalf("sync updates = %v, want runner-1 only, with %s", r.synced, oneGiB)
	}
}

// slow is a plugin that hangs on every container creation.
type slow struct{ release chan struct{} }

func (s slow) CreateContainer(context.Context, *api.PodSandbox, *api.Container) (*api.ContainerAdjustment, []*api.ContainerUpdate, error) {
	<-s.release
	return nil, nil, nil
}

func TestContainersStartWithoutThePlugin(t *testing.T) {
	annotated := runnerPod(map[string]string{nriswap.Annotation: oneGiB})
	t.Run("never connected", func(t *testing.T) {
		r := newRuntime(t, nil, nil)
		s := spec(4*gib, limitedSwap)
		create(t, r, annotated, s)
		if got := runcSwapMax(t, s.Linux.Resources); got != limitedSwap {
			t.Fatalf("memory.swap.max = %s, want the kubelet's %s", got, limitedSwap)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		r := newRuntime(t, nil, nil)
		r.connect(t, &nriswap.Plugin{Log: quiet{}}).Stop()
		s := spec(4*gib, limitedSwap)
		create(t, r, annotated, s)
		if got := runcSwapMax(t, s.Linux.Resources); got != limitedSwap {
			t.Fatalf("memory.swap.max = %s, want the kubelet's %s", got, limitedSwap)
		}
	})
	t.Run("hung", func(t *testing.T) {
		nri.SetPluginRequestTimeout(300 * time.Millisecond)
		t.Cleanup(func() { nri.SetPluginRequestTimeout(nri.DefaultPluginRequestTimeout) })
		r := newRuntime(t, nil, nil)
		p := slow{release: make(chan struct{})}
		t.Cleanup(func() { close(p.release) })
		r.connect(t, p)
		s := spec(4*gib, limitedSwap)
		create(t, r, annotated, s)
		if got := runcSwapMax(t, s.Linux.Resources); got != limitedSwap {
			t.Fatalf("memory.swap.max = %s, want the kubelet's %s", got, limitedSwap)
		}
	})
}
