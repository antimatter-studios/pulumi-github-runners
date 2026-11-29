package pipelinerunners

import (
	"fmt"
	"regexp"
	"strconv"

	"github.com/pulumi/pulumi-go-provider/infer"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// Kubernetes' LimitedSwap gives each container swap in proportion to its memory request, so a runner
// pod, which requests little and uses a lot, gets little: 128Mi of request on the Ryzen (30.2Gi of
// RAM, 72Gi of swap) is about 305Mi. Pool.swapPerContainer gives every container of the pool's
// runner pods a fixed amount instead. The pool marks its pods with an annotation, and the
// Controller's swapPlugin, a containerd NRI plugin on every node (provider/nriswap,
// provider/cmd/nri-runner-swap), sets each annotated container's cgroup memory.swap.max to it.

// swapPodAnnotation is the bytes of swap every container of a pod gets. It is nriswap.Annotation,
// which the plugin reads; a test keeps the two the same, so the provider does not link the plugin's
// NRI client.
const swapPodAnnotation = "runners.antimatter.studios/swap-per-container"

// swapPluginName names the plugin's DaemonSet, and the plugin to containerd.
const swapPluginName = "nri-runner-swap"

// nriSocketDir holds containerd's NRI socket, nri.sock. The directory is mounted, not the socket, so
// the plugin reaches the new socket after containerd restarts.
const nriSocketDir = "/var/run/nri"

// swapPluginImagePattern is an image pinned by digest.
var swapPluginImagePattern = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)

// SwapPlugin runs the NRI plugin that gives the runner pods of pools with swapPerContainer their
// fixed swap.
type SwapPlugin struct {
	Image             string            `pulumi:"image"`
	NodeSelector      map[string]string `pulumi:"nodeSelector,optional"`
	PriorityClassName *string           `pulumi:"priorityClassName,optional"`
}

func (s *SwapPlugin) Annotate(an infer.Annotator) {
	an.Describe(&s.Image, "The plugin image, pinned by digest: ghcr.io/antimatter-studios/"+swapPluginName+":<commit>@sha256:<digest>, which this repository's nri-runner-swap-image workflow publishes from provider/cmd/"+swapPluginName+".")
	an.Describe(&s.NodeSelector, "Only nodes with these labels run the plugin. Default: every node. Each node needs containerd with NRI enabled (the socket "+nriSocketDir+"/nri.sock); on one without it the plugin's pod does not start.")
	an.Describe(&s.PriorityClassName, "The plugin pods' PriorityClass. Default system-node-critical, so memory pressure, when swap matters, does not evict it first.")
}

// checkSwapPlugin refuses a plugin that cannot run.
func checkSwapPlugin(s SwapPlugin) error {
	if !swapPluginImagePattern.MatchString(s.Image) {
		return fmt.Errorf("swapPlugin.image %q must be pinned by digest, <image>@sha256:<64 hex>", s.Image)
	}
	return nil
}

// checkSwapPerContainer is the pool's swapPerContainer in bytes.
func checkSwapPerContainer(q string) (int64, error) {
	n, err := quantityBytes(q)
	if err != nil {
		return 0, fmt.Errorf("swapPerContainer %q %w", q, err)
	}
	// The plugin's own ceiling (nriswap's maxSwap): anything above it is a typo.
	if n > 1<<50 {
		return 0, fmt.Errorf("swapPerContainer %q is more than 1Pi", q)
	}
	return n, nil
}

// swapAnnotations is the runner pod's annotation for the pool's swapPerContainer, or none.
func swapAnnotations(a PoolArgs) map[string]any {
	if a.SwapPerContainer == nil {
		return nil
	}
	n, err := checkSwapPerContainer(*a.SwapPerContainer)
	if err != nil {
		// checkPool refused it before anything was built.
		return nil
	}
	return map[string]any{swapPodAnnotation: strconv.FormatInt(n, 10)}
}

// newSwapPlugin creates the plugin's DaemonSet in the controller's namespace.
//
// The plugin needs exactly one thing from its node: to connect to containerd's NRI socket, which is
// root's, mode 0600. So it runs as root in the node's own user namespace (no hostUsers: false), with
// every capability dropped, no privilege escalation, a read-only root and the runtime's seccomp
// profile: as the socket's owner it needs no capability to connect. It reads no Kubernetes API, so
// it has no service account token.
func newSwapPlugin(ctx *pulumi.Context, name, namespace string, s SwapPlugin, opts ...pulumi.ResourceOption) (*appsv1.DaemonSet, error) {
	labels := pulumi.StringMap{"app": pulumi.String(swapPluginName)}
	pod := &corev1.PodSpecArgs{
		AutomountServiceAccountToken:  pulumi.Bool(false),
		EnableServiceLinks:            pulumi.Bool(false),
		TerminationGracePeriodSeconds: pulumi.Int(5),
		PriorityClassName:             pulumi.String(orDefault(s.PriorityClassName, "system-node-critical")),
		// Every node, whatever its taints: a runner pod that lands on a node without the plugin
		// gets the kubelet's swap.
		Tolerations: corev1.TolerationArray{&corev1.TolerationArgs{Operator: pulumi.String("Exists")}},
		Containers: corev1.ContainerArray{&corev1.ContainerArgs{
			Name:            pulumi.String("plugin"),
			Image:           pulumi.String(s.Image),
			ImagePullPolicy: pulumi.String("IfNotPresent"),
			Args:            pulumi.StringArray{pulumi.String("-socket"), pulumi.String(nriSocketDir + "/nri.sock")},
			Resources: &corev1.ResourceRequirementsArgs{
				Requests: pulumi.StringMap{"cpu": pulumi.String("5m"), "memory": pulumi.String("16Mi")},
				Limits:   pulumi.StringMap{"memory": pulumi.String("64Mi")},
			},
			SecurityContext: &corev1.SecurityContextArgs{
				RunAsUser:                pulumi.Int(0),
				RunAsGroup:               pulumi.Int(0),
				RunAsNonRoot:             pulumi.Bool(false),
				AllowPrivilegeEscalation: pulumi.Bool(false),
				Privileged:               pulumi.Bool(false),
				ReadOnlyRootFilesystem:   pulumi.Bool(true),
				Capabilities:             &corev1.CapabilitiesArgs{Drop: pulumi.StringArray{pulumi.String("ALL")}},
				SeccompProfile:           &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")},
			},
			VolumeMounts: corev1.VolumeMountArray{
				&corev1.VolumeMountArgs{Name: pulumi.String("nri"), MountPath: pulumi.String(nriSocketDir)},
			},
		}},
		Volumes: corev1.VolumeArray{
			&corev1.VolumeArgs{Name: pulumi.String("nri"), HostPath: &corev1.HostPathVolumeSourceArgs{Path: pulumi.String(nriSocketDir), Type: pulumi.String("Directory")}},
		},
	}
	if len(s.NodeSelector) > 0 {
		pod.NodeSelector = pulumi.ToStringMap(s.NodeSelector)
	}
	return appsv1.NewDaemonSet(ctx, name+"-"+swapPluginName, &appsv1.DaemonSetArgs{
		Metadata: &metav1.ObjectMetaArgs{Name: pulumi.String(swapPluginName), Namespace: pulumi.String(namespace)},
		Spec: &appsv1.DaemonSetSpecArgs{
			Selector: &metav1.LabelSelectorArgs{MatchLabels: labels},
			Template: &corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{Labels: labels},
				Spec:     pod,
			},
		},
	}, opts...)
}
