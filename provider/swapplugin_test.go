package pipelinerunners

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/antimatter-studios/pulumi-pipeline-runners/provider/nriswap"
)

const testSwapImage = "ghcr.io/antimatter-studios/nri-runner-swap:abc1234@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// The pool writes the annotation the plugin reads.
func TestSwapAnnotationIsThePlugins(t *testing.T) {
	if swapPodAnnotation != nriswap.Annotation {
		t.Fatalf("pool annotation %q, plugin reads %q", swapPodAnnotation, nriswap.Annotation)
	}
}

func TestSwapPerContainerIsOnePodAnnotationInBytes(t *testing.T) {
	for in, want := range map[string]string{"1Gi": "1073741824", "512Mi": "536870912", "1G": "1000000000", "0": "0", "1073741824": "1073741824"} {
		a := basePool()
		a.SwapPerContainer = sp(in)
		if got := get(t, podTemplate(a), "metadata", "annotations", swapPodAnnotation); got != want {
			t.Errorf("swapPerContainer %s: annotation %v, want %s", in, got, want)
		}
		for _, name := range []string{"runner", "docker"} {
			if has(t, container(t, podTemplate(a), name), "resources", "limits", "swap") {
				t.Fatalf("%s: the swap is the pod's annotation, not a container resource", name)
			}
		}
	}
}

func TestSwapPerContainerKeepsTheBlockioClass(t *testing.T) {
	a := basePool()
	a.SwapPerContainer, a.BlockioClass = sp("1Gi"), sp("runner")
	annotations := get(t, podTemplate(a), "metadata", "annotations").(map[string]any)
	if len(annotations) != 2 || annotations[swapPodAnnotation] != "1073741824" || annotations[blockioPodAnnotation] != "runner" {
		t.Fatalf("annotations %v", annotations)
	}
}

func TestSwapPerContainerIsOffByDefault(t *testing.T) {
	if has(t, podTemplate(basePool()), "metadata") {
		t.Fatal("no annotation unless swapPerContainer is set")
	}
}

func TestCheckPoolSwapPerContainer(t *testing.T) {
	a := basePool()
	a.App = AppInput(GitHubAppArgs{AppID: pulumi.String("1"), InstallationID: pulumi.String("2"), PrivateKey: stringInput("k")})
	for _, q := range []string{"1Gi", "0", "1073741824", "500M", "1Pi"} {
		a.SwapPerContainer = sp(q)
		if err := checkPool(a); err != nil {
			t.Errorf("swapPerContainer %q refused: %v", q, err)
		}
	}
	for _, q := range []string{"", "1.5Gi", "-1", "1GiB", "lots", "99999999Pi", "2Pi"} {
		a.SwapPerContainer = sp(q)
		if err := checkPool(a); err == nil || !strings.Contains(err.Error(), "swapPerContainer") {
			t.Errorf("swapPerContainer %q: err %v, want a refusal naming swapPerContainer", q, err)
		}
	}
}

func TestSwapPluginIsOffByDefault(t *testing.T) {
	m := runController(t, ControllerArgs{})
	for _, r := range m.all {
		if r.typ == "kubernetes:apps/v1:DaemonSet" && strings.HasSuffix(r.name, swapPluginName) {
			t.Fatalf("unexpected DaemonSet %s", r.name)
		}
	}
}

func TestControllerSwapPluginDaemonSet(t *testing.T) {
	m := runController(t, ControllerArgs{Namespace: sp("arc"), SwapPlugin: &SwapPlugin{Image: testSwapImage}})
	ds := m.find(t, "kubernetes:apps/v1:DaemonSet", "-"+swapPluginName)
	meta := ds.inputs["metadata"].ObjectValue()
	if meta["namespace"].StringValue() != "arc" || meta["name"].StringValue() != swapPluginName {
		t.Fatalf("metadata %v", meta)
	}
	pod := ds.inputs["spec"].ObjectValue()["template"].ObjectValue()["spec"].ObjectValue()
	if pod["automountServiceAccountToken"].BoolValue() {
		t.Fatal("the plugin reads no Kubernetes API, so it needs no service account token")
	}
	if pod["priorityClassName"].StringValue() != "system-node-critical" {
		t.Fatalf("priority class %v", pod["priorityClassName"])
	}
	if pod.HasValue("nodeSelector") {
		t.Fatal("every node unless a nodeSelector is given")
	}
	if pod.HasValue("hostNetwork") || pod.HasValue("hostPID") || pod.HasValue("hostIPC") {
		t.Fatal("the plugin needs none of the node's namespaces")
	}
	// hostUsers stays the default, true: the socket is the node root's, and only the node's root can
	// open it without a capability.
	if pod.HasValue("hostUsers") {
		t.Fatalf("hostUsers %v", pod["hostUsers"])
	}
	tolerations := pod["tolerations"].ArrayValue()
	if len(tolerations) != 1 || tolerations[0].ObjectValue()["operator"].StringValue() != "Exists" || tolerations[0].ObjectValue().HasValue("key") {
		t.Fatalf("tolerations %v, want one that tolerates every taint", tolerations)
	}
	volumes := pod["volumes"].ArrayValue()
	if len(volumes) != 1 {
		t.Fatalf("volumes %v, want only the NRI socket's directory", volumes)
	}
	hostPath := volumes[0].ObjectValue()["hostPath"].ObjectValue()
	if hostPath["path"].StringValue() != "/var/run/nri" || hostPath["type"].StringValue() != "Directory" {
		t.Fatalf("host path %v", hostPath)
	}
	containers := pod["containers"].ArrayValue()
	if len(containers) != 1 {
		t.Fatalf("containers %v", containers)
	}
	c := containers[0].ObjectValue()
	if c["image"].StringValue() != testSwapImage {
		t.Fatalf("image %v", c["image"])
	}
	if args := c["args"].ArrayValue(); len(args) != 2 || args[0].StringValue() != "-socket" || args[1].StringValue() != "/var/run/nri/nri.sock" {
		t.Fatalf("args %v", args)
	}
	mounts := c["volumeMounts"].ArrayValue()
	if len(mounts) != 1 || mounts[0].ObjectValue()["mountPath"].StringValue() != "/var/run/nri" {
		t.Fatalf("mounts %v", mounts)
	}
	if limits := c["resources"].ObjectValue()["limits"].ObjectValue(); len(limits) != 1 || limits["memory"].StringValue() != "64Mi" {
		t.Fatalf("limits %v, want only a small memory limit", limits)
	}
	sc := c["securityContext"].ObjectValue()
	if sc["runAsUser"].NumberValue() != 0 || sc["runAsNonRoot"].BoolValue() || sc["allowPrivilegeEscalation"].BoolValue() ||
		sc["privileged"].BoolValue() || !sc["readOnlyRootFilesystem"].BoolValue() {
		t.Errorf("security context %v", sc)
	}
	if drop := sc["capabilities"].ObjectValue()["drop"].ArrayValue(); len(drop) != 1 || drop[0].StringValue() != "ALL" {
		t.Errorf("keeps capabilities %v", drop)
	}
	if sc["capabilities"].ObjectValue().HasValue("add") {
		t.Errorf("adds capabilities %v", sc["capabilities"])
	}
	if sc["seccompProfile"].ObjectValue()["type"].StringValue() != "RuntimeDefault" {
		t.Errorf("seccomp %v", sc["seccompProfile"])
	}
}

func TestControllerSwapPluginNodeSelectorAndPriorityClass(t *testing.T) {
	m := runController(t, ControllerArgs{SwapPlugin: &SwapPlugin{
		Image:             testSwapImage,
		NodeSelector:      map[string]string{"kubernetes.io/hostname": "ryzen"},
		PriorityClassName: sp("runners-high"),
	}})
	pod := m.find(t, "kubernetes:apps/v1:DaemonSet", "-"+swapPluginName).inputs["spec"].ObjectValue()["template"].ObjectValue()["spec"].ObjectValue()
	if pod["priorityClassName"].StringValue() != "runners-high" {
		t.Fatalf("priority class %v", pod["priorityClassName"])
	}
	if sel := pod["nodeSelector"].ObjectValue(); len(sel) != 1 || sel["kubernetes.io/hostname"].StringValue() != "ryzen" {
		t.Fatalf("node selector %v", sel)
	}
}

func TestAControllerWithAnUnpinnedSwapPluginCreatesNothing(t *testing.T) {
	for _, image := range []string{"", "ghcr.io/antimatter-studios/nri-runner-swap:latest", "ghcr.io/antimatter-studios/nri-runner-swap@sha256:abc"} {
		m := &mocks{}
		err := pulumi.RunErr(func(ctx *pulumi.Context) error {
			_, err := NewController(ctx, "arc", ControllerArgs{SwapPlugin: &SwapPlugin{Image: image}})
			return err
		}, pulumi.WithMocks("project", "stack", m))
		if err == nil || !strings.Contains(err.Error(), "swapPlugin.image") || len(m.all) != 0 {
			t.Errorf("image %q: err %v, %d resources", image, err, len(m.all))
		}
	}
}
