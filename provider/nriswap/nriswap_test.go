package nriswap

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/containerd/nri/pkg/api"
)

type recorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *recorder) Infof(format string, args ...any) { r.add("info: "+format, args...) }
func (r *recorder) Warnf(format string, args ...any) { r.add("warning: "+format, args...) }

func (r *recorder) add(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, fmt.Sprintf(format, args...))
}

func (r *recorder) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.lines, "\n")
}

const (
	gib        = int64(1) << 30
	kubeletVal = "319815680" // LimitedSwap's share for a 128Mi request on the Ryzen, about 305Mi
)

func pod(annotations map[string]string) *api.PodSandbox {
	return &api.PodSandbox{Id: "pod-1", Name: "ryzen-linux-x64-abcde-runner-xyz", Namespace: "arc-runners-ryzen", Annotations: annotations}
}

func ctr(limit int64, unified map[string]string) *api.Container {
	res := &api.LinuxResources{Memory: &api.LinuxMemory{}, Unified: unified}
	if limit != 0 {
		res.Memory.Limit = api.Int64(&limit)
		res.Memory.Swap = api.Int64(&limit)
	}
	return &api.Container{
		Id: "ctr-1", PodSandboxId: "pod-1", Name: "runner", State: api.ContainerState_CONTAINER_CREATED,
		Linux: &api.LinuxContainer{Resources: res},
	}
}

func annotated(v string) map[string]string { return map[string]string{Annotation: v} }

func TestSwapReadsTheAnnotation(t *testing.T) {
	for _, tc := range []struct {
		annotations map[string]string
		want        int64
		ok, err     bool
	}{
		{annotations: nil},
		{annotations: map[string]string{"other": "1"}},
		{annotations: annotated("1073741824"), want: gib, ok: true},
		{annotations: annotated(" 1073741824\n"), want: gib, ok: true},
		{annotations: annotated("0"), want: 0, ok: true},
		{annotations: annotated("1125899906842624"), want: 1 << 50, ok: true},
		{annotations: annotated("1125899906842625"), err: true},
		{annotations: annotated("1Gi"), err: true},
		{annotations: annotated(""), err: true},
		{annotations: annotated("-1"), err: true},
		{annotations: annotated("1.5"), err: true},
		{annotations: annotated("9223372036854775807"), err: true},
	} {
		got, ok, err := Swap(pod(tc.annotations))
		if got != tc.want || ok != tc.ok || (err != nil) != tc.err {
			t.Errorf("Swap(%v) = %d, %v, %v; want %d, %v, error %v", tc.annotations, got, ok, err, tc.want, tc.ok, tc.err)
		}
	}
}

func TestCreateSetsTheUnifiedSwap(t *testing.T) {
	log := &recorder{}
	p := &Plugin{Log: log}
	adjust, updates, err := p.CreateContainer(context.Background(), pod(annotated("1073741824")), ctr(4*gib, map[string]string{UnifiedKey: kubeletVal}))
	if err != nil || len(updates) != 0 {
		t.Fatalf("CreateContainer = %v, %v; want no error and no updates", updates, err)
	}
	if got := adjust.GetLinux().GetResources().GetUnified(); len(got) != 1 || got[UnifiedKey] != "1073741824" {
		t.Fatalf("unified = %v, want only %s=1073741824", got, UnifiedKey)
	}
	// The memory fields stay the kubelet's: an adjusted limit would also reset memory.swap.
	if m := adjust.GetLinux().GetResources().GetMemory(); m != nil {
		t.Fatalf("memory adjusted: %v", m)
	}
	want := "info: create: container runner in pod arc-runners-ryzen/ryzen-linux-x64-abcde-runner-xyz: memory.swap.max " + kubeletVal + " -> 1073741824 bytes (memory limit 4294967296)"
	if log.all() != want {
		t.Fatalf("log = %q, want %q", log.all(), want)
	}
}

func TestCreateWithoutAMemoryLimit(t *testing.T) {
	log := &recorder{}
	adjust, _, err := (&Plugin{Log: log}).CreateContainer(context.Background(), pod(annotated("1073741824")), ctr(0, nil))
	if err != nil || adjust.GetLinux().GetResources().GetUnified()[UnifiedKey] != "1073741824" {
		t.Fatalf("CreateContainer = %v, %v", adjust, err)
	}
	if !strings.HasSuffix(log.all(), "memory.swap.max unset -> 1073741824 bytes (memory limit none)") {
		t.Fatalf("log = %q", log.all())
	}
}

func TestCreateLeavesOtherPodsAlone(t *testing.T) {
	for name, annotations := range map[string]map[string]string{
		"no annotations":         nil,
		"other annotations":      {"blockio.resources.beta.kubernetes.io/pod": "runner"},
		"malformed annotation":   annotated("1Gi"),
		"already the same value": annotated(kubeletVal),
	} {
		t.Run(name, func(t *testing.T) {
			log := &recorder{}
			adjust, updates, err := (&Plugin{Log: log}).CreateContainer(context.Background(), pod(annotations), ctr(4*gib, map[string]string{UnifiedKey: kubeletVal}))
			if adjust != nil || updates != nil || err != nil {
				t.Fatalf("CreateContainer = %v, %v, %v; want nothing", adjust, updates, err)
			}
			if name == "malformed annotation" {
				if !strings.HasPrefix(log.all(), "warning: create: container runner in pod arc-runners-ryzen/") {
					t.Fatalf("log = %q, want a warning", log.all())
				}
			} else if log.all() != "" {
				t.Fatalf("log = %q, want nothing", log.all())
			}
		})
	}
}

func TestUpdateKeepsTheSwap(t *testing.T) {
	p := &Plugin{Log: &recorder{}}
	limit := 6 * gib
	resized := &api.LinuxResources{Memory: &api.LinuxMemory{Limit: api.Int64(&limit)}, Unified: map[string]string{UnifiedKey: "479723520"}}
	updates, err := p.UpdateContainer(context.Background(), pod(annotated("1073741824")), ctr(4*gib, nil), resized)
	if err != nil || len(updates) != 1 {
		t.Fatalf("UpdateContainer = %v, %v; want one update", updates, err)
	}
	if u := updates[0]; u.GetContainerId() != "ctr-1" || u.GetLinux().GetResources().GetUnified()[UnifiedKey] != "1073741824" || u.GetLinux().GetResources().GetMemory() != nil {
		t.Fatalf("update = %v", u)
	}
	updates, err = p.UpdateContainer(context.Background(), pod(nil), ctr(4*gib, nil), resized)
	if updates != nil || err != nil {
		t.Fatalf("UpdateContainer of another pod = %v, %v; want nothing", updates, err)
	}
}

func TestSynchronizeFixesExistingContainers(t *testing.T) {
	runner := pod(annotated("1073741824"))
	house := &api.PodSandbox{Id: "pod-2", Name: "coredns", Namespace: "kube-system"}
	mk := func(id, podID string, state api.ContainerState, unified map[string]string) *api.Container {
		c := ctr(4*gib, unified)
		c.Id, c.PodSandboxId, c.State = id, podID, state
		return c
	}
	ctrs := []*api.Container{
		mk("runner", "pod-1", api.ContainerState_CONTAINER_RUNNING, map[string]string{UnifiedKey: kubeletVal}),
		mk("done", "pod-1", api.ContainerState_CONTAINER_STOPPED, map[string]string{UnifiedKey: kubeletVal}),
		mk("set", "pod-1", api.ContainerState_CONTAINER_RUNNING, map[string]string{UnifiedKey: "1073741824"}),
		mk("dns", "pod-2", api.ContainerState_CONTAINER_RUNNING, map[string]string{UnifiedKey: "0"}),
		mk("orphan", "pod-9", api.ContainerState_CONTAINER_RUNNING, nil),
	}
	updates, err := (&Plugin{Log: &recorder{}}).Synchronize(context.Background(), []*api.PodSandbox{runner, house}, ctrs)
	if err != nil || len(updates) != 1 {
		t.Fatalf("Synchronize = %v, %v; want one update", updates, err)
	}
	if u := updates[0]; u.GetContainerId() != "runner" || !u.GetIgnoreFailure() || u.GetLinux().GetResources().GetUnified()[UnifiedKey] != "1073741824" {
		t.Fatalf("update = %v", u)
	}
}
