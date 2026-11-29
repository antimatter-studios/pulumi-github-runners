package pipelinerunners

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource/plugin"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
)

// When the runner-gate agent owns a pool's maxRunners, a deploy must leave the live value alone.
// Helm cannot be told to leave one field to someone else: whenever the maxRunners it renders differs
// from the one in its last release, the upgrade writes the rendered value over the live one, and
// ignoring the value in Pulumi only freezes a stale one. So the deploy reads the scale set's live
// spec.maxRunners and renders exactly that value, and the upgrade writes back what is already there. Leaving maxRunners out of the values is not an option: ARC reads a missing
// maxRunners as unlimited, and the merge would delete the live field.
//
// The read cannot go through the kubernetes provider as a Pulumi read (a get of the CustomResource):
// the engine fails the whole deployment when the object does not exist, which it does not on the
// pool's first deploy. So the plugin reads it with its own client, set up from the same kubeconfig,
// context and cluster as the kubernetes provider the pool's Helm release uses.

// autoscalingRunnerSets is ARC's scale set resource, which the gha-runner-scale-set chart creates
// in the pool's namespace under the scale set's name.
var autoscalingRunnerSets = schema.GroupVersionResource{Group: "actions.github.com", Version: "v1alpha1", Resource: "autoscalingrunnersets"}

// kubernetesProviderType is the URN type of a kubernetes provider resource.
const kubernetesProviderType = "pulumi:providers:kubernetes"

// kubeAccess is what reaches the cluster: the kubernetes provider's kubeconfig (a path or the
// file's contents), context and cluster settings, with pulumi-kubernetes's meaning for each.
type kubeAccess struct {
	Kubeconfig string
	Context    string
	Cluster    string
}

// scaleSetReader reads a scale set's live spec.maxRunners. found is false when the scale set does
// not exist; err is any other failure to read it.
type scaleSetReader interface {
	liveMaxRunners(ctx context.Context, namespace, name string) (value int, found bool, err error)
}

// newScaleSetReader builds the reader for a cluster. Tests replace it.
var newScaleSetReader = func(k kubeAccess) (scaleSetReader, error) {
	clientConfig, err := k.clientConfig()
	if err != nil {
		return nil, err
	}
	rest, err := clientConfig.ClientConfig()
	if err != nil {
		return nil, fmt.Errorf("kubeconfig: %w", err)
	}
	client, err := dynamic.NewForConfig(rest)
	if err != nil {
		return nil, err
	}
	return dynamicScaleSetReader{client}, nil
}

// clientConfig loads the kubeconfig the way pulumi-kubernetes does: an existing file's path, or
// else the file's contents; when empty, the default loading rules ($KUBECONFIG, ~/.kube/config).
func (k kubeAccess) clientConfig() (clientcmd.ClientConfig, error) {
	overrides := &clientcmd.ConfigOverrides{CurrentContext: k.Context}
	overrides.Context.Cluster = k.Cluster
	if k.Kubeconfig == "" {
		rules := clientcmd.NewDefaultClientConfigLoadingRules()
		return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, overrides), nil
	}
	contents := []byte(k.Kubeconfig)
	if path := expandHome(k.Kubeconfig); !strings.Contains(path, "\n") {
		if b, err := os.ReadFile(path); err == nil {
			contents = b
		}
	}
	config, err := clientcmd.Load(contents)
	if err != nil {
		return nil, fmt.Errorf("kubeconfig: %w", err)
	}
	return clientcmd.NewDefaultClientConfig(*config, overrides), nil
}

func expandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return home + strings.TrimPrefix(path, "~")
}

type dynamicScaleSetReader struct{ client dynamic.Interface }

func (r dynamicScaleSetReader) liveMaxRunners(ctx context.Context, namespace, name string) (int, bool, error) {
	set, err := r.client.Resource(autoscalingRunnerSets).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// No scale set, or no ARC CRD yet: either way the chart is about to create it.
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return maxRunnersOf(set)
}

// maxRunnersOf is a live scale set's spec.maxRunners. A scale set without one counts as not found,
// so the deploy writes the start value: a missing maxRunners is unlimited to ARC, and a limit is
// the safe side.
func maxRunnersOf(set *unstructured.Unstructured) (int, bool, error) {
	v, ok, err := unstructured.NestedFieldNoCopy(set.Object, "spec", "maxRunners")
	if err != nil || !ok || v == nil {
		return 0, false, err
	}
	var n int64
	switch v := v.(type) {
	case int64:
		n = v
	case float64:
		if v != float64(int64(v)) {
			return 0, false, fmt.Errorf("spec.maxRunners %v is not a whole number", v)
		}
		n = int64(v)
	default:
		return 0, false, fmt.Errorf("spec.maxRunners %v is a %T, not a number", v, v)
	}
	if n < 0 {
		return 0, false, fmt.Errorf("spec.maxRunners %d is negative", n)
	}
	return int(n), true, nil
}

// deployMaxRunners is the maxRunners a deploy renders for a pool whose live value the agent owns:
// the live value when the scale set exists, else where a new scale set starts. A failed read stops
// the deploy rather than guess, since a wrong guess overwrites the agent's value.
func deployMaxRunners(ctx context.Context, r scaleSetReader, a PoolArgs, namespace string) (int, error) {
	v, found, err := r.liveMaxRunners(ctx, namespace, a.ScaleSetName)
	if err != nil {
		return 0, fmt.Errorf("pool %s: reading the live maxRunners of AutoscalingRunnerSet %s/%s, which the runner-gate agent owns, failed, so the deploy stops rather than overwrite it with a guess: %w",
			a.ID, namespace, a.ScaleSetName, err)
	}
	if !found {
		return agentStartMaxRunners(a), nil
	}
	return v, nil
}

// agentStartMaxRunners is where a new scale set starts when the agent owns its maxRunners: the
// declared maxRunners, else 1 (or minRunners, which the chart requires maxRunners to reach), which
// the agent raises with the load.
func agentStartMaxRunners(a PoolArgs) int { return intOr(a.MaxRunners, max(1, intOr(a.MinRunners, 0))) }

// liveMaxRunnersOutput is deployMaxRunners for the pool's cluster, as an Output the release values
// wait on. The read happens while the program runs, before the Helm upgrade: the agent can change
// the value between the two, and the upgrade then writes back the value read. That window is a few
// seconds, and the agent corrects it on its next pass; it is accepted.
func liveMaxRunnersOutput(ctx *pulumi.Context, a PoolArgs, namespace string, opts []pulumi.ResourceOption) (pulumi.IntOutput, error) {
	ro, err := pulumi.NewResourceOptions(opts...)
	if err != nil {
		return pulumi.IntOutput{}, err
	}
	providers := ro.Providers
	if ro.Provider != nil {
		providers = append(providers, ro.Provider)
	}
	urns := pulumi.Array{}
	for _, p := range providers {
		urns = append(urns, p.URN())
	}
	return urns.ToArrayOutput().ApplyTWithContext(ctx.Context(), func(c context.Context, urns []any) (pulumi.IntOutput, error) {
		access, known, err := kubeAccessFor(ctx, urns)
		if err != nil {
			return pulumi.IntOutput{}, fmt.Errorf("pool %s: finding the cluster to read the live maxRunners from: %w", a.ID, err)
		}
		if !known {
			// Only in a preview, with the kubernetes provider itself still to be created: its
			// cluster cannot be read yet, so the value is shown as unknown.
			return pulumi.UnsafeUnknownOutput(nil).ApplyT(func(any) int { return 0 }).(pulumi.IntOutput), nil
		}
		reader, err := newScaleSetReader(access)
		if err != nil {
			return pulumi.IntOutput{}, fmt.Errorf("pool %s: connecting to the cluster to read the live maxRunners: %w", a.ID, err)
		}
		v, err := deployMaxRunners(c, reader, a, namespace)
		if err != nil {
			return pulumi.IntOutput{}, err
		}
		return pulumi.Int(v).ToIntOutput(), nil
	}).(pulumi.IntOutput), nil
}

// kubeAccessFor is the cluster access of the kubernetes provider among the pool's providers, read
// from the engine's state of it; with none, the stack's kubernetes config, as the default provider
// reads it. known is false when the provider has no state yet (a preview creating it).
func kubeAccessFor(ctx *pulumi.Context, urns []any) (kubeAccess, bool, error) {
	for _, u := range urns {
		urn, _ := u.(pulumi.URN)
		if resource.URN(urn).Type() != kubernetesProviderType {
			continue
		}
		var got struct {
			ID    string         `pulumi:"id"`
			State map[string]any `pulumi:"state"`
		}
		// The provider's state holds its inputs, the kubeconfig among them, as a secret; the
		// plugin uses it only to connect and never outputs it.
		if _, err := ctx.InvokePackageRaw("pulumi:pulumi:getResource", map[string]any{"urn": string(urn)}, &got, ""); err != nil {
			return kubeAccess{}, false, fmt.Errorf("reading kubernetes provider %s: %w", urn, err)
		}
		if got.ID == "" || got.ID == plugin.UnknownStringValue {
			if ctx.DryRun() {
				return kubeAccess{}, false, nil
			}
			return kubeAccess{}, false, fmt.Errorf("kubernetes provider %s has no state", urn)
		}
		access := kubeAccess{}
		for key, field := range map[string]*string{"kubeconfig": &access.Kubeconfig, "context": &access.Context, "cluster": &access.Cluster} {
			switch v := got.State[key].(type) {
			case nil:
			case string:
				if v == plugin.UnknownStringValue {
					return kubeAccess{}, false, nil
				}
				*field = v
			default:
				return kubeAccess{}, false, fmt.Errorf("kubernetes provider %s: %s is a %T, not a string", urn, key, v)
			}
		}
		return access, true, nil
	}
	return kubeAccess{
		Kubeconfig: config.Get(ctx, "kubernetes:kubeconfig"),
		Context:    config.Get(ctx, "kubernetes:context"),
		Cluster:    config.Get(ctx, "kubernetes:cluster"),
	}, true, nil
}
