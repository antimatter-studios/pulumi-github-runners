// Package nriswap is a containerd NRI plugin that gives every container of an annotated pod a fixed
// amount of swap.
//
// Kubernetes' LimitedSwap sizes each container's swap in proportion to its memory request: a
// container requesting 128Mi on a node with 30.2Gi of RAM and 72Gi of swap gets about 305Mi. A
// runner pod requests little and uses a lot, so the pods that need swap most get the least. A pod
// whose template carries Annotation instead gets that many bytes of swap in each of its containers,
// whatever their requests.
//
// How the value reaches the cgroup. On cgroup v2 the kubelet sets a container's swap as the unified
// resource memory.swap.max (CRI LinuxContainerResources.Unified), not as the OCI memory.swap field,
// and the plugin overrides that same key:
//
//   - containerd's CRI turns the CRI resources into the OCI spec: memory.limit L, memory.swap L (the
//     "no swap" default when the CRI swap field is unset) and unified["memory.swap.max"] = the
//     kubelet's value.
//   - runc (cgroupfs or systemd driver) writes memory.swap.max = memory.swap - memory.limit = 0 from
//     the OCI fields first (cgroups.ConvertMemorySwapToCgroupV2Value), then writes every unified
//     key last, so unified["memory.swap.max"] is what the container ends up with.
//   - The OCI memory.swap field cannot carry the value anyway: NRI's spec generator (the one
//     containerd applies adjustments with) ignores a Swap adjustment on create, and containerd's
//     NRI update path does not carry a swap limit either. memory.swap is also memory+swap, so it
//     needs a memory limit to express a swap size, and has no form for "N bytes of swap, no memory
//     limit". memory.swap.max is the swap alone and does not depend on memory.max.
//
// The plugin is fail-safe. Containers in pods without the annotation are never touched, so house
// services keep the kubelet's value. A pod with a malformed annotation is logged and left alone. The
// plugin never returns an error to containerd, which would fail the container's creation; if it is
// not running, or hangs past containerd's plugin timeout, containerd creates the container without
// it, with the kubelet's swap.
package nriswap

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/containerd/nri/pkg/api"
)

// Annotation on a pod is the swap, in bytes, every container in the pod gets: a whole number, 0 for
// none.
const Annotation = "runners.antimatter.studios/swap-per-container"

// UnifiedKey is the cgroup v2 file the swap goes to, as a unified resource.
const UnifiedKey = "memory.swap.max"

// maxSwap is the largest value accepted: the kernel's own ceiling for memory.swap.max is far above
// any machine's swap, and anything larger than this is a typo.
const maxSwap = 1 << 50

// Logger is what the plugin logs through.
type Logger interface {
	Infof(format string, args ...any)
	Warnf(format string, args ...any)
}

// Plugin adjusts the swap of every container whose pod carries Annotation.
type Plugin struct {
	Log Logger
}

// Swap reads the pod's annotation: the bytes of swap its containers get, and whether it asks for
// any. An annotation that is not a whole number of bytes is an error, and asks for nothing.
func Swap(pod *api.PodSandbox) (int64, bool, error) {
	raw, ok := pod.GetAnnotations()[Annotation]
	if !ok {
		return 0, false, nil
	}
	raw = strings.TrimSpace(raw)
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 || n > maxSwap {
		return 0, false, fmt.Errorf("annotation %s=%q is not a whole number of bytes between 0 and %d", Annotation, raw, int64(maxSwap))
	}
	return n, true, nil
}

// wanted is the unified value to set for the container, or "" to leave it alone: the pod does not
// ask for swap, its annotation is malformed, or the container already has that value. It logs every
// change it asks for, and every annotation it cannot read.
func (p *Plugin) wanted(event string, pod *api.PodSandbox, ctr *api.Container, current map[string]string, limit int64) string {
	n, ok, err := Swap(pod)
	if err != nil {
		p.Log.Warnf("%s: container %s in pod %s/%s: %v; leaving its swap as it is", event, ctr.GetName(), pod.GetNamespace(), pod.GetName(), err)
		return ""
	}
	if !ok {
		return ""
	}
	value := strconv.FormatInt(n, 10)
	before, set := current[UnifiedKey]
	if set && before == value {
		return ""
	}
	if !set {
		before = "unset"
	}
	memory := "none"
	if limit > 0 {
		memory = strconv.FormatInt(limit, 10)
	}
	p.Log.Infof("%s: container %s in pod %s/%s: %s %s -> %s bytes (memory limit %s)",
		event, ctr.GetName(), pod.GetNamespace(), pod.GetName(), UnifiedKey, before, value, memory)
	return value
}

// CreateContainer sets the new container's swap.
func (p *Plugin) CreateContainer(_ context.Context, pod *api.PodSandbox, ctr *api.Container) (*api.ContainerAdjustment, []*api.ContainerUpdate, error) {
	res := ctr.GetLinux().GetResources()
	value := p.wanted("create", pod, ctr, res.GetUnified(), res.GetMemory().GetLimit().GetValue())
	if value == "" {
		return nil, nil, nil
	}
	adjust := &api.ContainerAdjustment{}
	adjust.AddLinuxUnified(UnifiedKey, value)
	return adjust, nil, nil
}

// UpdateContainer keeps the swap through a resource update, such as an in-place resize: the
// kubelet's update carries its own memory.swap.max, recomputed from the new request.
func (p *Plugin) UpdateContainer(_ context.Context, pod *api.PodSandbox, ctr *api.Container, r *api.LinuxResources) ([]*api.ContainerUpdate, error) {
	value := p.wanted("update", pod, ctr, r.GetUnified(), r.GetMemory().GetLimit().GetValue())
	if value == "" {
		return nil, nil
	}
	return []*api.ContainerUpdate{update(ctr, value)}, nil
}

// Synchronize sets the swap of the containers that already exist when the plugin connects: those
// created while it was not running, for example before it was first deployed or while it
// restarted.
func (p *Plugin) Synchronize(_ context.Context, pods []*api.PodSandbox, ctrs []*api.Container) ([]*api.ContainerUpdate, error) {
	byID := make(map[string]*api.PodSandbox, len(pods))
	for _, pod := range pods {
		byID[pod.GetId()] = pod
	}
	var updates []*api.ContainerUpdate
	for _, ctr := range ctrs {
		pod, ok := byID[ctr.GetPodSandboxId()]
		if !ok {
			continue
		}
		if s := ctr.GetState(); s != api.ContainerState_CONTAINER_CREATED && s != api.ContainerState_CONTAINER_RUNNING {
			continue
		}
		res := ctr.GetLinux().GetResources()
		value := p.wanted("synchronize", pod, ctr, res.GetUnified(), res.GetMemory().GetLimit().GetValue())
		if value == "" {
			continue
		}
		u := update(ctr, value)
		// A container that stops while the update is applied must not fail the plugin's
		// registration.
		u.SetIgnoreFailure()
		updates = append(updates, u)
	}
	return updates, nil
}

func update(ctr *api.Container, value string) *api.ContainerUpdate {
	u := &api.ContainerUpdate{}
	u.SetContainerId(ctr.GetId())
	u.AddLinuxUnified(UnifiedKey, value)
	return u
}
