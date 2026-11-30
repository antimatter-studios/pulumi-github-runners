package pipelinerunners

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
)

// PoolVM runs each job in a throwaway copy of a QEMU guest instead of in the runner container: the
// pod is a launcher (fs-windows-test-harness's vm-runner image) that boots a copy of a published
// base, hands the guest ARC's just-in-time configuration, its job-started hooks and the jobs'
// environment, and deletes the copy when the one job ends. It is how the pool runs Windows jobs on a
// Linux node. The pod has no podman sidecar; the guest is the job's machine.
type PoolVM struct {
	Image     string `pulumi:"image"`
	BasePath  string `pulumi:"basePath"`
	CPUs      *int   `pulumi:"cpus,optional"`
	MemoryMiB *int   `pulumi:"memoryMiB,optional"`
	// Timeout is the job's limit in seconds, after which the launcher stops waiting for the guest.
	Timeout *int `pulumi:"timeout,optional"`
}

func (v *PoolVM) Annotate(an infer.Annotator) {
	an.Describe(&v.Image, "The launcher image, pinned by digest: fs-windows-test-harness's vm-runner (ghcr.io/antimatter-studios/fswth-vm-runner).")
	an.Describe(&v.BasePath, "The node directory holding the published base, mounted read-only at /base: what `local-vm.py publish-base` writes, e.g. /var/lib/fswth/x64/current. Every node that runs the pool needs it.")
	an.Describe(&v.CPUs, "The guest's virtual CPUs, and the pod's CPU request and limit. Default 4.")
	an.Describe(&v.MemoryMiB, "The guest's memory in MiB. The pod requests and is limited to this plus "+fmt.Sprint(vmMemoryOverheadMiB)+" MiB for QEMU and the launcher, so the pod is Guaranteed and never killed for memory it was promised. Default 6144.")
	an.Describe(&v.Timeout, "Seconds a job may run before the launcher gives up on it. Default 21600 (six hours).")
}

const (
	vmMemoryOverheadMiB = 1024
	vmBaseMount         = "/base"
	vmWorkMount         = "/work"
	vmGuestEnv          = "FSWTH_GUEST_ENV"
	// Where the launcher puts the hook directory and the runner, as Git for Windows' bash names them.
	vmGuestHooksDir     = "/c/fswth-hooks"
	vmGuestExternalsDir = "/c/actions-runner/externals"
)

var vmImagePattern = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+(:[A-Za-z0-9._-]+)?@sha256:[0-9a-f]{64}$`)

func vmCPUs(v PoolVM) int      { return intOr(v.CPUs, 4) }
func vmMemoryMiB(v PoolVM) int { return intOr(v.MemoryMiB, 6144) }
func vmTimeout(v PoolVM) int   { return intOr(v.Timeout, 6*3600) }

// checkPoolVM refuses what a VM pool cannot honour: everything that configures the runner container
// or its podman sidecar, and the cache hooks, which write Linux paths.
func checkPoolVM(a PoolArgs) error {
	v := *a.VM
	if !vmImagePattern.MatchString(v.Image) {
		return fmt.Errorf("vm.image %q must be an image pinned by digest", v.Image)
	}
	if !strings.HasPrefix(v.BasePath, "/") || strings.Contains(v.BasePath, "..") {
		return fmt.Errorf("vm.basePath %q must be an absolute node path", v.BasePath)
	}
	if vmCPUs(v) < 1 || vmMemoryMiB(v) < 1024 || vmTimeout(v) < 60 {
		return fmt.Errorf("vm needs cpus >= 1, memoryMiB >= 1024 and timeout >= 60")
	}
	conflicts := map[string]bool{
		"image":               a.Image != nil,
		"podmanImage":         a.PodmanImage != nil,
		"registryMirror":      a.RegistryMirror != nil,
		"cratesMirror":        a.CratesMirror != nil,
		"actionsCache":        a.ActionsCache != nil,
		"cpuRequest":          a.CPURequest != nil,
		"cpuLimit":            a.CPULimit != nil,
		"memoryRequest":       a.MemoryRequest != nil,
		"memoryLimit":         a.MemoryLimit != nil,
		"dockerMemoryRequest": a.DockerMemoryRequest != nil,
		"dockerMemoryLimit":   a.DockerMemoryLimit != nil,
		"dockerStorageLimit":  a.DockerStorageLimit != nil,
		"podResources":        a.PodResources != nil,
		"swapPerContainer":    a.SwapPerContainer != nil,
		"maxRunnersAgent":     a.MaxRunnersAgent != nil && a.MaxRunnersAgent.Enabled != nil && *a.MaxRunnersAgent.Enabled,
	}
	for _, name := range []string{"image", "podmanImage", "registryMirror", "cratesMirror", "actionsCache", "cpuRequest", "cpuLimit", "memoryRequest", "memoryLimit", "dockerMemoryRequest", "dockerMemoryLimit", "dockerStorageLimit", "podResources", "swapPerContainer", "maxRunnersAgent"} {
		if conflicts[name] {
			return fmt.Errorf("%s does not apply to a vm pool: the job runs in the guest, sized by vm", name)
		}
	}
	return nil
}

// vmHookFiles rewrites the hook directory for the guest: the hooks run under Git for Windows' bash
// from C:\fswth-hooks, and the fork check finds node in the guest's runner.
func vmHookFiles(files map[string]string) map[string]string {
	out := make(map[string]string, len(files))
	for name, content := range files {
		content = strings.ReplaceAll(content, hooksDir+"/", vmGuestHooksDir+"/")
		content = strings.ReplaceAll(content, "/home/runner/externals", vmGuestExternalsDir)
		out[name] = content
	}
	return out
}

// vmGuestEnvironment is what every job in the guest gets: the pool's defaults, the hook's
// variables, then the claim URL, as podTemplate merges them for a container runner.
func vmGuestEnvironment(a PoolArgs) map[string]string {
	env := map[string]string{}
	for k, v := range knownStringMap(a.Env) {
		env[k] = v
	}
	if a.Hook != nil {
		for k, v := range knownStringMap(a.Hook.Env) {
			env[k] = v
		}
	}
	if a.GateClaim != nil {
		env[gateClaimEnv] = gateClaimURL(*a.GateClaim)
	}
	return env
}

func vmPodTemplate(a PoolArgs) map[string]any {
	v := *a.VM
	guestEnv, _ := json.Marshal(vmGuestEnvironment(a))
	memory := fmt.Sprintf("%dMi", vmMemoryMiB(v)+vmMemoryOverheadMiB)
	cpu := fmt.Sprint(vmCPUs(v))
	// Requests equal limits: a fixed, Guaranteed share, so the guest's memory is never reclaimed
	// from under it and the node never runs more guests than it can hold.
	resources := map[string]any{
		"cpu":               cpu,
		"memory":            memory,
		"ephemeral-storage": orDefault(a.EphemeralStorageLimit, "40Gi"),
	}
	limits := map[string]any{}
	requests := map[string]any{}
	for k, val := range resources {
		limits[k] = val
		requests[k] = val
	}
	for res, count := range a.Devices {
		limits[res] = count
		requests[res] = count
	}
	if slot := slotResource(a); slot != "" {
		requests[slot] = "1"
		limits[slot] = "1"
	}
	runner := map[string]any{
		// ARC hands the just-in-time configuration to the container named runner.
		"name":  "runner",
		"image": v.Image,
		"args": []any{
			"--cpus", cpu,
			"--memory-mib", fmt.Sprint(vmMemoryMiB(v)),
			"--timeout", fmt.Sprint(vmTimeout(v)),
			"--hooks", hooksDir,
			"--env-json", vmGuestEnv,
		},
		"env":       envList(map[string]string{vmGuestEnv: string(guestEnv)}),
		"resources": map[string]any{"requests": requests, "limits": limits},
		"securityContext": map[string]any{
			"allowPrivilegeEscalation": false,
			"capabilities":             map[string]any{"drop": []any{"ALL"}},
			"seccompProfile":           map[string]any{"type": "RuntimeDefault"},
		},
		"volumeMounts": []any{
			map[string]any{"name": "work", "mountPath": vmWorkMount},
			map[string]any{"name": "tmp", "mountPath": "/tmp"},
			map[string]any{"name": "base", "mountPath": vmBaseMount, "readOnly": true},
			map[string]any{"name": "hooks", "mountPath": hooksDir, "readOnly": true},
		},
	}
	spec := map[string]any{
		"automountServiceAccountToken": false,
		"hostUsers":                    false,
		"dnsConfig":                    map[string]any{"options": []any{map[string]any{"name": "ndots", "value": "1"}}},
		// Time for Windows to shut down cleanly when the pod is deleted.
		"terminationGracePeriodSeconds": 300,
		"containers":                    []any{runner},
		"volumes": []any{
			// The guest's overlay disk: node-local, bounded.
			map[string]any{"name": "work", "emptyDir": map[string]any{"sizeLimit": orDefault(a.WorkVolumeSize, "40Gi")}},
			map[string]any{"name": "tmp", "emptyDir": map[string]any{}},
			map[string]any{"name": "base", "hostPath": map[string]any{"path": v.BasePath, "type": "Directory"}},
			map[string]any{"name": "hooks", "configMap": map[string]any{"name": hooksConfigMap, "defaultMode": 0o555}},
		},
	}
	if len(a.NodeSelector) > 0 {
		spec["nodeSelector"] = a.NodeSelector
	}
	if a.PriorityClassName != nil && *a.PriorityClassName != "" {
		spec["priorityClassName"] = *a.PriorityClassName
	}
	if a.TopologySpread != nil && *a.TopologySpread {
		spec["topologySpreadConstraints"] = []any{map[string]any{
			"maxSkew":           1,
			"topologyKey":       "kubernetes.io/hostname",
			"whenUnsatisfiable": "DoNotSchedule",
			"labelSelector":     map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/component": "runner"}},
		}}
	}
	t := map[string]any{"spec": spec}
	if class := orDefault(a.BlockioClass, ""); class != "" {
		t["metadata"] = map[string]any{"annotations": map[string]any{blockioPodAnnotation: class}}
	}
	return t
}
