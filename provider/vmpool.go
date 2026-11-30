package pipelinerunners

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"k8s.io/apimachinery/pkg/api/resource"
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
	// MemoryRequest and CPURequest are what the scheduler counts: a small share, like the Linux runners'.
	MemoryRequest *string `pulumi:"memoryRequest,optional"`
	CPURequest    *string `pulumi:"cpuRequest,optional"`
}

func (v *PoolVM) Annotate(an infer.Annotator) {
	an.Describe(&v.Image, "The launcher image, pinned by digest: fs-windows-test-harness's vm-runner (ghcr.io/antimatter-studios/fswth-vm-runner).")
	an.Describe(&v.BasePath, "The node directory holding the published base, mounted read-only at /base: what `local-vm.py publish-base` writes, e.g. /var/lib/fswth/x64/current. Every node that runs the pool needs it.")
	an.Describe(&v.CPUs, "The guest's virtual CPUs. The pod has no CPU limit, as the Linux runners have none; it requests cpuRequest. Default 4.")
	an.Describe(&v.MemoryMiB, "The guest's memory in MiB (its -m). The pod's memory limit is this plus "+fmt.Sprint(vmMemoryOverheadMiB)+" MiB for QEMU and the launcher, so the guest can use all of it without being killed; the launcher's balloon gives back what the guest does not use. Default 6144.")
	an.Describe(&v.MemoryRequest, "The pod's memory request: what the scheduler counts, a small share like the Linux runners'. The guest may grow to memoryMiB above it. Default "+vmDefaultMemoryRequest+".")
	an.Describe(&v.CPURequest, "The pod's CPU request, its weight when the node's CPU is contended. Default "+vmDefaultCPURequest+".")
	an.Describe(&v.Timeout, "Seconds a job may run before the launcher gives up on it. Default 21600 (six hours).")
}

const (
	vmMemoryOverheadMiB = 1024
	// The default requests: small, like the Linux runners', so the pool scales with the node's real use (the gate
	// and its agent) and not with a reservation per guest.
	vmDefaultMemoryRequest = "512Mi"
	vmDefaultCPURequest    = "250m"
	vmBaseMount            = "/base"
	vmWorkMount            = "/work"
	vmGuestEnv             = "FSWTH_GUEST_ENV"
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
	limit := resource.MustParse(fmt.Sprintf("%dMi", vmMemoryMiB(v)+vmMemoryOverheadMiB))
	for name, q := range map[string]*string{"vm.memoryRequest": v.MemoryRequest, "vm.cpuRequest": v.CPURequest} {
		if q == nil {
			continue
		}
		parsed, err := resource.ParseQuantity(*q)
		if err != nil || parsed.Sign() <= 0 {
			return fmt.Errorf("%s %q must be a positive Kubernetes quantity", name, *q)
		}
		if name == "vm.memoryRequest" && parsed.Cmp(limit) > 0 {
			return fmt.Errorf("vm.memoryRequest %s is more than the pod's limit, memoryMiB + %d MiB", *q, vmMemoryOverheadMiB)
		}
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
	}
	for _, name := range []string{"image", "podmanImage", "registryMirror", "cratesMirror", "actionsCache", "cpuRequest", "cpuLimit", "memoryRequest", "memoryLimit", "dockerMemoryRequest", "dockerMemoryLimit", "dockerStorageLimit", "podResources", "swapPerContainer"} {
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

// vmGuestEnvSecret is the Secret in the pool's namespace that holds the guest environment, as JSON
// under the key FSWTH_GUEST_ENV; the launcher reads it from its own environment.
const vmGuestEnvSecret = "vm-guest-env"

// newVMGuestEnv writes the guest environment into vmGuestEnvSecret, as a Pulumi secret. Runner pods
// read it when they start, so a change reaches the next job without a new pod template.
func newVMGuestEnv(ctx *pulumi.Context, name, namespace string, a PoolArgs, opts ...pulumi.ResourceOption) (*corev1.Secret, error) {
	raw, _ := json.Marshal(vmGuestEnvironment(a))
	return corev1.NewSecret(ctx, name+"-guest-env", &corev1.SecretArgs{
		Metadata:   &metav1.ObjectMetaArgs{Name: pulumi.String(vmGuestEnvSecret), Namespace: pulumi.String(namespace)},
		Type:       pulumi.String("Opaque"),
		StringData: pulumi.StringMap{vmGuestEnv: pulumi.ToSecret(pulumi.String(string(raw))).(pulumi.StringOutput)},
	}, opts...)
}

func vmPodTemplate(a PoolArgs) map[string]any {
	v := *a.VM
	cpu := fmt.Sprint(vmCPUs(v))
	// Small requests and a memory limit that holds the whole guest: the pod is counted by what the scheduler
	// should reserve (like the Linux runners), may grow to the guest's size without being killed, and the
	// launcher's balloon gives back what the guest does not use. No CPU limit, as for the Linux runners.
	storage := orDefault(a.EphemeralStorageLimit, "40Gi")
	requests := map[string]any{
		"cpu":               orDefault(v.CPURequest, vmDefaultCPURequest),
		"memory":            orDefault(v.MemoryRequest, vmDefaultMemoryRequest),
		"ephemeral-storage": storage,
	}
	limits := map[string]any{
		"memory":            fmt.Sprintf("%dMi", vmMemoryMiB(v)+vmMemoryOverheadMiB),
		"ephemeral-storage": storage,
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
		// From the pool's Secret, not the spec: the guest environment carries the pool's env, keys
		// included, and the scale set's spec is readable by anyone who may read the pool's objects.
		"env": []any{map[string]any{"name": vmGuestEnv, "valueFrom": map[string]any{
			"secretKeyRef": map[string]any{"name": vmGuestEnvSecret, "key": vmGuestEnv}}}},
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
