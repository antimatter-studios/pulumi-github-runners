package pipelinerunners

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// fakeScaleSet is a scale set's live maxRunners as a reader sees it.
type fakeScaleSet struct {
	value int
	found bool
	err   error
	// Filled in by the reader: what it was asked for, and with which cluster access.
	reads  []string
	access []kubeAccess
}

func (f *fakeScaleSet) liveMaxRunners(_ context.Context, namespace, name string) (int, bool, error) {
	f.reads = append(f.reads, namespace+"/"+name)
	return f.value, f.found, f.err
}

// fakeLiveMaxRunners makes the pools read the scale set from f instead of a cluster.
func fakeLiveMaxRunners(t *testing.T, f fakeScaleSet) *fakeScaleSet {
	t.Helper()
	saved := newScaleSetReader
	t.Cleanup(func() { newScaleSetReader = saved })
	newScaleSetReader = func(k kubeAccess) (scaleSetReader, error) {
		f.access = append(f.access, k)
		return &f, nil
	}
	return &f
}

func agentPool() PoolArgs {
	a := withApp(basePool())
	a.MaxRunnersAgent = &PoolMaxRunnersAgent{Enabled: bp(true)}
	return a
}

func deployedMaxRunners(t *testing.T, m *mocks) float64 {
	t.Helper()
	return m.find(t, "kubernetes:helm.sh/v3:Release", "-scale-set").inputs["values"].ObjectValue()["maxRunners"].NumberValue()
}

func TestADeployRendersTheLiveMaxRunners(t *testing.T) {
	f := fakeLiveMaxRunners(t, fakeScaleSet{value: 7, found: true})
	a := agentPool()
	a.MaxRunners = ip(16)
	if got := deployedMaxRunners(t, runPool(t, a)); got != 7 {
		t.Fatalf("maxRunners %v, want the live 7, not the declared 16", got)
	}
	if want := []string{"arc-runners-acme/ryzen-linux-x64"}; len(f.reads) != 1 || f.reads[0] != want[0] {
		t.Fatalf("read %v, want %v: the chart's scale set in the pool's namespace", f.reads, want)
	}
}

// The agent can lower a pool to 0; the deploy keeps that too.
func TestADeployKeepsALiveMaxRunnersOfZero(t *testing.T) {
	fakeLiveMaxRunners(t, fakeScaleSet{value: 0, found: true})
	if got := deployedMaxRunners(t, runPool(t, agentPool())); got != 0 {
		t.Fatalf("maxRunners %v, want the live 0", got)
	}
}

func TestANewScaleSetStartsAtOne(t *testing.T) {
	fakeLiveMaxRunners(t, fakeScaleSet{found: false})
	if got := deployedMaxRunners(t, runPool(t, agentPool())); got != 1 {
		t.Fatalf("maxRunners %v, want 1 for a scale set not created yet", got)
	}
	a := agentPool()
	a.MaxRunners = ip(4)
	if got := deployedMaxRunners(t, runPool(t, a)); got != 4 {
		t.Fatalf("maxRunners %v, want the declared start value 4", got)
	}
}

func TestAFailedReadStopsTheDeploy(t *testing.T) {
	fakeLiveMaxRunners(t, fakeScaleSet{err: errors.New("connection refused")})
	m := &mocks{}
	err := pulumi.RunErr(func(ctx *pulumi.Context) error {
		_, err := NewPool(ctx, "acme", agentPool())
		return err
	}, pulumi.WithMocks("project", "stack", m))
	if err == nil || !strings.Contains(err.Error(), "connection refused") || !strings.Contains(err.Error(), "arc-runners-acme/ryzen-linux-x64") {
		t.Fatalf("err %v, want the read's failure and the scale set named", err)
	}
}

func TestAPoolWithoutTheAgentReadsNothing(t *testing.T) {
	f := fakeLiveMaxRunners(t, fakeScaleSet{value: 7, found: true})
	a := withApp(basePool())
	m := runPool(t, a)
	if got := deployedMaxRunners(t, m); got != 2 {
		t.Fatalf("maxRunners %v, want the default 2", got)
	}
	a.MaxRunners = ip(5)
	if got := deployedMaxRunners(t, runPool(t, a)); got != 5 {
		t.Fatalf("maxRunners %v, want the declared 5", got)
	}
	if len(f.reads) != 0 || len(f.access) != 0 {
		t.Fatalf("read the cluster for a pool the agent does not own: %v", f.reads)
	}
}

// The read uses the cluster of the kubernetes provider the pool's release uses.
func TestTheReadUsesThePoolsKubernetesProvider(t *testing.T) {
	f := fakeLiveMaxRunners(t, fakeScaleSet{value: 3, found: true})
	m := &mocks{}
	err := pulumi.RunErr(func(ctx *pulumi.Context) error {
		cluster, err := kubernetes.NewProvider(ctx, "cluster", &kubernetes.ProviderArgs{
			Kubeconfig: pulumi.ToSecret(pulumi.String("apiVersion: v1\nkind: Config\n")).(pulumi.StringOutput),
			Context:    pulumi.String("ryzen"),
		})
		if err != nil {
			return err
		}
		_, err = NewPool(ctx, "acme", agentPool(), pulumi.Providers(cluster))
		return err
	}, pulumi.WithMocks("project", "stack", m))
	if err != nil {
		t.Fatal(err)
	}
	want := kubeAccess{Kubeconfig: "apiVersion: v1\nkind: Config\n", Context: "ryzen"}
	if len(f.access) != 1 || f.access[0] != want {
		t.Fatalf("access %+v, want %+v", f.access, want)
	}
	if got := deployedMaxRunners(t, m); got != 3 {
		t.Fatalf("maxRunners %v, want the live 3", got)
	}
}

func TestMaxRunnersOfALiveScaleSet(t *testing.T) {
	for _, c := range []struct {
		name  string
		spec  map[string]any
		value int
		found bool
		err   bool
	}{
		{"set", map[string]any{"maxRunners": int64(7)}, 7, true, false},
		{"zero", map[string]any{"maxRunners": int64(0)}, 0, true, false},
		{"float", map[string]any{"maxRunners": float64(5)}, 5, true, false},
		// No maxRunners is unlimited to ARC: the deploy writes a start value instead.
		{"missing", map[string]any{"minRunners": int64(0)}, 0, false, false},
		{"fraction", map[string]any{"maxRunners": 1.5}, 0, false, true},
		{"negative", map[string]any{"maxRunners": int64(-1)}, 0, false, true},
		{"string", map[string]any{"maxRunners": "7"}, 0, false, true},
	} {
		set := &unstructured.Unstructured{Object: map[string]any{"spec": c.spec}}
		v, found, err := maxRunnersOf(set)
		if v != c.value || found != c.found || (err != nil) != c.err {
			t.Errorf("%s: got %d %v %v, want %d %v error=%v", c.name, v, found, err, c.value, c.found, c.err)
		}
	}
}

// The kubeconfig is a path or the file's contents, as pulumi-kubernetes reads it.
func TestKubeconfigIsAPathOrContents(t *testing.T) {
	const kubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: ryzen
  cluster: {server: "https://10.0.0.1:6443"}
- name: other
  cluster: {server: "https://10.0.0.2:6443"}
users:
- name: admin
  user: {token: t}
contexts:
- name: ryzen
  context: {cluster: ryzen, user: admin}
current-context: ryzen
`
	path := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(path, []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		access kubeAccess
		server string
	}{
		{"contents", kubeAccess{Kubeconfig: kubeconfig}, "https://10.0.0.1:6443"},
		{"path", kubeAccess{Kubeconfig: path}, "https://10.0.0.1:6443"},
		{"cluster override", kubeAccess{Kubeconfig: kubeconfig, Cluster: "other"}, "https://10.0.0.2:6443"},
	} {
		cc, err := c.access.clientConfig()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		rest, err := cc.ClientConfig()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if rest.Host != c.server {
			t.Errorf("%s: host %s, want %s", c.name, rest.Host, c.server)
		}
	}
	if _, err := (kubeAccess{Kubeconfig: "{not yaml"}).clientConfig(); err == nil {
		t.Error("a broken kubeconfig loaded")
	}
}
