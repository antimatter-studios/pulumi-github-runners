package pipelinerunners

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func sp(s string) *string { return &s }
func bp(b bool) *bool     { return &b }
func ip(i int) *int       { return &i }

func basePool() PoolArgs {
	return PoolArgs{ID: "acme", ConfigURL: "https://github.com/acme", ScaleSetName: "ryzen-linux-x64"}
}

// get walks a decoded tree by keys and indexes, failing the test where the path does not exist.
func get(t *testing.T, v any, path ...any) any {
	t.Helper()
	// Through JSON, so a test reads the values exactly as Helm will.
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var cur any
	if err := json.Unmarshal(raw, &cur); err != nil {
		t.Fatal(err)
	}
	for _, step := range path {
		switch s := step.(type) {
		case string:
			m, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("at %v: not a map", step)
			}
			if cur, ok = m[s]; !ok {
				t.Fatalf("missing %q in %v", s, path)
			}
		case int:
			l, ok := cur.([]any)
			if !ok || s >= len(l) {
				t.Fatalf("at %v: no index %d", path, s)
			}
			cur = l[s]
		}
	}
	return cur
}

func has(t *testing.T, v any, path ...any) bool {
	t.Helper()
	raw, _ := json.Marshal(v)
	var cur any
	_ = json.Unmarshal(raw, &cur)
	for _, step := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = m[step.(string)]; !ok {
			return false
		}
	}
	return true
}

func container(t *testing.T, tpl map[string]any, name string) map[string]any {
	t.Helper()
	for _, c := range get(t, tpl, "spec", "containers").([]any) {
		if c.(map[string]any)["name"] == name {
			return c.(map[string]any)
		}
	}
	t.Fatalf("no container %s", name)
	return nil
}

func env(t *testing.T, c map[string]any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, e := range c["env"].([]any) {
		m := e.(map[string]any)
		out[m["name"].(string)] = m["value"].(string)
	}
	return out
}

// Each test below is one of the antimatter-vps constraints; the names say what broke without it.

func TestRootInThePodIsNotRootOnTheNode(t *testing.T) {
	tpl := podTemplate(basePool())
	if get(t, tpl, "spec", "hostUsers") != false {
		t.Fatal("hostUsers must be false")
	}
	if get(t, tpl, "spec", "automountServiceAccountToken") != false {
		t.Fatal("runner pods must not get a Kubernetes token")
	}
	for _, name := range []string{"runner", "docker"} {
		if container(t, tpl, name)["securityContext"].(map[string]any)["privileged"] == true {
			t.Fatalf("%s is privileged", name)
		}
	}
}

func TestDottedNamesAreLookedUpAsGivenFirst(t *testing.T) {
	opt := get(t, podTemplate(basePool()), "spec", "dnsConfig", "options", 0).(map[string]any)
	if opt["name"] != "ndots" || opt["value"] != "1" {
		t.Fatalf("got %v", opt)
	}
}

func TestTheRunnerImageIsPinnedByDigestAndOverridable(t *testing.T) {
	if c := container(t, podTemplate(basePool()), "runner"); c["image"] != DefaultRunnerImage || !strings.Contains(DefaultRunnerImage, "@sha256:") {
		t.Fatalf("image %v", c["image"])
	}
	a := basePool()
	a.Image = sp("example/runner@sha256:abc")
	if c := container(t, podTemplate(a), "runner"); c["image"] != "example/runner@sha256:abc" {
		t.Fatalf("image %v", c["image"])
	}
}

var wantRunnerCommand = []any{"sh", "-c", "for i in $(seq 1 120); do [ -S /run/docker/docker.sock ] && break; sleep 0.5; done; exec /home/runner/run.sh"}

func TestRunnerWaitsForPodmanSocketBeforeStarting(t *testing.T) {
	cmd := container(t, podTemplate(basePool()), "runner")["command"]
	if !reflect.DeepEqual(cmd, wantRunnerCommand) {
		t.Fatalf("runner command %v, want %v", cmd, wantRunnerCommand)
	}
}

func TestDockerIsTheRootlessPodmanSidecar(t *testing.T) {
	tpl := podTemplate(basePool())
	runner, docker := container(t, tpl, "runner"), container(t, tpl, "docker")
	e := env(t, runner)
	if e["DOCKER_HOST"] != "unix:///run/docker/docker.sock" || e["DOCKER_BUILDKIT"] != "0" {
		t.Fatalf("runner env %v", e)
	}
	sc := docker["securityContext"].(map[string]any)
	caps := sc["capabilities"].(map[string]any)["add"].([]any)
	if !reflect.DeepEqual(caps, []any{"SYS_ADMIN", "NET_ADMIN", "SYS_PTRACE"}) {
		t.Fatalf("sidecar capabilities %v: SYS_PTRACE is what docker exec and health checks need", caps)
	}
	if sc["procMount"] != "Unmasked" || sc["runAsUser"] != float64(0) {
		t.Fatalf("sidecar security %v", sc)
	}
	cmd := strings.Join(toStrings(docker["command"].([]any)), " ")
	for _, want := range []string{"catatonit", "podman healthcheck run", "podman system service --time=0 unix:///run/docker/docker.sock"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("sidecar command lacks %q", want)
		}
	}
}

func TestThePodmanConfigStripsOomScoreAdjAndUsesNoCgroups(t *testing.T) {
	f := podmanFiles(nil, defaultClusterDomain)
	if !strings.Contains(f["containers.conf"], `cgroups = "disabled"`) || !strings.Contains(f["containers.conf"], `crun = ["/etc/arc-podman/crun"]`) {
		t.Fatalf("containers.conf:\n%s", f["containers.conf"])
	}
	for _, ns := range []string{`netns = "bridge"`, `utsns = "private"`, `ipcns = "private"`} {
		if !strings.Contains(f["containers.conf"], ns) {
			t.Errorf("containers.conf lacks %s", ns)
		}
	}
	if !strings.Contains(f["storage.conf"], `mount_program = ""`) {
		t.Fatal("storage must be the kernel's overlay, not fuse-overlayfs")
	}

	// The wrapper itself, run against a process spec like the one podman writes.
	dir := t.TempDir()
	spec := filepath.Join(dir, "process.json")
	if err := os.WriteFile(spec, []byte(`{"args":["sh"],"oomScoreAdj":0,"cwd":"/"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeCrun := filepath.Join(dir, "crun")
	wrapper := strings.Replace(f["crun"], "exec /usr/bin/crun", "exec true", 1)
	if err := os.WriteFile(fakeCrun, []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(fakeCrun, "exec", "--process="+spec, "ctr")
	cmd.Env = append(os.Environ(), "PATH="+gnuSedPath(t, dir)+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, _ := os.ReadFile(spec)
	if strings.Contains(string(got), "oomScoreAdj") {
		t.Fatalf("oomScoreAdj survived: %s", got)
	}
	var parsed map[string]any
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("the wrapper left invalid JSON: %s", got)
	}
}

// On the Ryzen, k3s keeps container layers and emptyDirs under a directory with a default ACL of
// other r-x, and a socket dovecot binds 0666 came out 0664 (rest-mail e2e, 2026-11-28). The sidecar
// strips that ACL before podman starts, and after it a new file keeps the mode its creator asked for.
func TestTheSidecarStripsInheritedDefaultACLsBeforePodman(t *testing.T) {
	cmd := strings.Join(toStrings(container(t, podTemplate(basePool()), "docker")["command"].([]any)), " ")
	strip := strings.Index(cmd, podmanConfigDir+"/strip-default-acls /var/lib/containers /home/runner/_work /tmp")
	if strip < 0 || strip > strings.Index(cmd, "exec podman system service") {
		t.Fatalf("the sidecar must strip default ACLs before podman starts: %s", cmd)
	}
	if !strings.HasPrefix(podmanFiles(nil, defaultClusterDomain)["strip-default-acls"], "#!/usr/bin/env python3\n") {
		t.Fatal("strip-default-acls runs as an executable from the podman ConfigMap")
	}

	if runtime.GOOS != "linux" {
		t.Skip("POSIX ACLs: Linux only")
	}
	for _, tool := range []string{"python3", "setfacl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	dir := t.TempDir()
	nested := filepath.Join(dir, "storage", "overlay")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("setfacl", "-R", "-d", "-m", "u::rwx,g::rwx,o::r-x", dir).CombinedOutput(); err != nil {
		t.Skipf("the test directory's filesystem takes no ACLs: %v: %s", err, out)
	}
	want := os.FileMode(0o666) &^ umask(t)
	if got := createMode(t, nested, "before"); got == want {
		t.Skipf("the default ACL did not change a new file's mode (%v); nothing to test", got)
	}

	script := filepath.Join(t.TempDir(), "strip-default-acls")
	if err := os.WriteFile(script, []byte(podmanFiles(nil, defaultClusterDomain)["strip-default-acls"]), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(script, dir, filepath.Join(dir, "missing")).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if got := createMode(t, nested, "after"); got != want {
		t.Fatalf("a file made 0666 is %v after the strip, want %v", got, want)
	}
	// And in a directory made after the strip, which must inherit nothing.
	fresh := filepath.Join(nested, "fresh")
	if err := os.Mkdir(fresh, 0o777); err != nil {
		t.Fatal(err)
	}
	if got := createMode(t, fresh, "file"); got != want {
		t.Fatalf("a file made 0666 in a new directory is %v, want %v", got, want)
	}
}

// createMode makes dir/name with mode 0666 and returns the mode it got.
func createMode(t *testing.T, dir, name string) os.FileMode {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

// umask reads the process's umask without changing it, which syscall.Umask would do process-wide.
func umask(t *testing.T) os.FileMode {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if v, ok := strings.CutPrefix(line, "Umask:"); ok {
			m, err := strconv.ParseUint(strings.TrimSpace(v), 8, 32)
			if err != nil {
				t.Fatal(err)
			}
			return os.FileMode(m)
		}
	}
	t.Fatal("no Umask in /proc/self/status")
	return 0
}

func TestTmpAndTheCheckoutAreSharedWithTheSidecar(t *testing.T) {
	tpl := podTemplate(basePool())
	for _, name := range []string{"runner", "docker"} {
		mounts := map[string]string{}
		for _, m := range container(t, tpl, name)["volumeMounts"].([]any) {
			mm := m.(map[string]any)
			mounts[mm["name"].(string)] = mm["mountPath"].(string)
		}
		if mounts["tmp"] != "/tmp" || mounts["work"] != "/home/runner/_work" {
			t.Fatalf("%s mounts %v", name, mounts)
		}
	}
	work := get(t, tpl, "spec", "volumes", 0).(map[string]any)
	if work["name"] != "work" || work["emptyDir"].(map[string]any)["sizeLimit"] != "10Gi" {
		t.Fatalf("work volume %v: node-local, never network storage", work)
	}
}

// No CPU or memory limit by default: the owner's decision, runners use whatever is free.
func TestSizingDefaultsAndNoCPULimitUnlessAsked(t *testing.T) {
	r := container(t, podTemplate(basePool()), "runner")["resources"].(map[string]any)
	if r["requests"].(map[string]any)["cpu"] != "100m" || r["requests"].(map[string]any)["memory"] != "256Mi" {
		t.Fatalf("requests %v", r["requests"])
	}
	lim := r["limits"].(map[string]any)
	if _, ok := lim["cpu"]; ok {
		t.Fatal("no CPU limit by default")
	}
	if _, ok := lim["memory"]; ok || lim["ephemeral-storage"] != "10Gi" {
		t.Fatalf("limits %v: no memory limit by default, only the disk limit", lim)
	}
	if dl := container(t, podTemplate(basePool()), "docker")["resources"].(map[string]any)["limits"].(map[string]any); dl["memory"] != nil || dl["ephemeral-storage"] != "20Gi" {
		t.Fatalf("sidecar limits %v: no memory limit by default, only the disk limit", dl)
	}
	a := basePool()
	a.CPULimit, a.DockerMemoryLimit = sp("2"), sp("6Gi")
	tpl := podTemplate(a)
	if container(t, tpl, "runner")["resources"].(map[string]any)["limits"].(map[string]any)["cpu"] != "2" {
		t.Fatal("cpuLimit not applied")
	}
	if container(t, tpl, "docker")["resources"].(map[string]any)["limits"].(map[string]any)["memory"] != "6Gi" {
		t.Fatal("dockerMemoryLimit not applied")
	}
}

func TestDockerMemoryRequest(t *testing.T) {
	if r := container(t, podTemplate(basePool()), "docker")["resources"].(map[string]any)["requests"].(map[string]any); r["memory"] != "128Mi" {
		t.Fatalf("sidecar requests %v, want 128Mi by default", r)
	}
	a := basePool()
	a.MemoryRequest, a.DockerMemoryRequest = sp("1Gi"), sp("1Gi")
	tpl := podTemplate(a)
	if r := container(t, tpl, "docker")["resources"].(map[string]any)["requests"].(map[string]any); r["memory"] != "1Gi" {
		t.Fatalf("sidecar requests %v: dockerMemoryRequest not applied", r)
	}
	if r := container(t, tpl, "runner")["resources"].(map[string]any)["requests"].(map[string]any); r["memory"] != "1Gi" {
		t.Fatalf("runner requests %v: memoryRequest not applied", r)
	}
	if l := container(t, tpl, "docker")["resources"].(map[string]any)["limits"].(map[string]any); l["memory"] != nil {
		t.Fatalf("sidecar limits %v: a request must not bring a memory limit", l)
	}
}

func TestPodResourcesAreOneSharedBudget(t *testing.T) {
	if has(t, podTemplate(basePool()), "spec", "resources") {
		t.Fatal("no pod-level resources unless asked")
	}
	a := basePool()
	a.PodResources = &PodResources{CPULimit: sp("4"), MemoryLimit: sp("2Gi"), CPURequest: sp("500m"), MemoryRequest: sp("512Mi")}
	a.CPULimit = sp("8")
	a.Devices = map[string]string{"devic.es/kvm": "1"}
	tpl := podTemplate(a)
	got := get(t, tpl, "spec", "resources")
	want := map[string]any{"limits": map[string]any{"cpu": "4", "memory": "2Gi"}, "requests": map[string]any{"cpu": "500m", "memory": "512Mi"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	for name, limits := range map[string]map[string]any{
		"runner": {"ephemeral-storage": "10Gi", "devic.es/kvm": "1"},
		"docker": {"ephemeral-storage": "20Gi", "devic.es/kvm": "1"},
	} {
		if got := get(t, container(t, tpl, name), "resources", "limits"); !reflect.DeepEqual(got, limits) {
			t.Errorf("%s limits: got %v, want %v", name, got, limits)
		}
	}
	t.Run("CPU limit only", func(t *testing.T) {
		a.MemoryLimit, a.DockerMemoryLimit = sp("4Gi"), sp("4Gi")
		a.PodResources = &PodResources{CPULimit: sp("4"), MemoryRequest: sp("512Mi")}
		tpl := podTemplate(a)
		for _, name := range []string{"runner", "docker"} {
			limits := get(t, container(t, tpl, name), "resources", "limits").(map[string]any)
			if limits["memory"] != "4Gi" || limits["cpu"] != nil {
				t.Errorf("%s limits: got %v, want the container memory limit only", name, limits)
			}
		}
	})
	t.Run("memory limit only", func(t *testing.T) {
		a.PodResources = &PodResources{MemoryLimit: sp("2Gi"), CPURequest: sp("500m")}
		limits := get(t, container(t, podTemplate(a), "runner"), "resources", "limits").(map[string]any)
		if limits["cpu"] != "8" || limits["memory"] != nil {
			t.Errorf("runner limits: got %v, want the container CPU limit only", limits)
		}
	})
}

func TestTopologySpreadIsHardAndOptional(t *testing.T) {
	if has(t, podTemplate(basePool()), "spec", "topologySpreadConstraints") {
		t.Fatal("off by default: a one-node cluster has nothing to spread across")
	}
	a := basePool()
	a.TopologySpread = bp(true)
	c := get(t, podTemplate(a), "spec", "topologySpreadConstraints", 0).(map[string]any)
	if c["whenUnsatisfiable"] != "DoNotSchedule" || c["maxSkew"] != float64(1) || c["topologyKey"] != "kubernetes.io/hostname" {
		t.Fatalf("got %v", c)
	}
}

func TestNodeSelectorPinsThePoolsRunners(t *testing.T) {
	if has(t, podTemplate(basePool()), "spec", "nodeSelector") {
		t.Fatal("none by default")
	}
	a := basePool()
	a.NodeSelector = map[string]string{"kubernetes.io/hostname": "s2"}
	if got := get(t, podTemplate(a), "spec", "nodeSelector", "kubernetes.io/hostname"); got != "s2" {
		t.Fatalf("got %v", got)
	}
}

func TestDevicesComeFromDevicePluginsNotHostPaths(t *testing.T) {
	a := basePool()
	a.Devices = map[string]string{"devic.es/fuse": "1", "devic.es/kvm": "1"}
	tpl := podTemplate(a)
	for _, name := range []string{"runner", "docker"} {
		// The sidecar needs them too: containers a job starts with `docker run --device` run there.
		lim := container(t, tpl, name)["resources"].(map[string]any)["limits"].(map[string]any)
		if lim["devic.es/fuse"] != "1" || lim["devic.es/kvm"] != "1" {
			t.Fatalf("%s limits %v", name, lim)
		}
	}
	raw, _ := json.Marshal(tpl)
	if strings.Contains(string(raw), "hostPath") {
		t.Fatal("a hostPath device cannot start with hostUsers: false")
	}
	sc := container(t, tpl, "runner")["securityContext"].(map[string]any)
	if sc["appArmorProfile"].(map[string]any)["type"] != "Unconfined" {
		t.Fatal("FUSE mounts need AppArmor unconfined on the runner")
	}
}

func TestSlotsAreOptionalAndTakenByTheRunnerOnly(t *testing.T) {
	for _, slots := range []*PoolSlots{nil, {}, {Enabled: bp(false), ResourceName: sp("example.com/slot")}} {
		a := basePool()
		a.Slots = slots
		raw, _ := json.Marshal(podTemplate(a))
		if strings.Contains(string(raw), "slot") {
			t.Fatalf("slots %+v: a pool without slots must schedule as before, got %s", slots, raw)
		}
	}
	for want, slots := range map[string]*PoolSlots{
		defaultSlotResource: {Enabled: bp(true)},
		"example.com/slot":  {Enabled: bp(true), ResourceName: sp("example.com/slot")},
	} {
		a := basePool()
		a.Slots = slots
		tpl := podTemplate(a)
		resources := container(t, tpl, "runner")["resources"].(map[string]any)
		// Requests and limits both: the API server refuses an extended resource whose request
		// differs from its limit.
		if resources["requests"].(map[string]any)[want] != "1" || resources["limits"].(map[string]any)[want] != "1" {
			t.Fatalf("runner resources %v, want one %s", resources, want)
		}
		// One per pod: the sidecar taking one too would halve the node's runners.
		raw, _ := json.Marshal(container(t, tpl, "docker"))
		if strings.Contains(string(raw), want) {
			t.Fatalf("the docker sidecar takes a slot: %s", raw)
		}
	}
}

func TestTheHookIsMountedAndCalledBeforeEveryJob(t *testing.T) {
	tpl := podTemplate(basePool())
	if env(t, container(t, tpl, "runner"))["ACTIONS_RUNNER_HOOK_JOB_STARTED"] != "/etc/arc-hooks/job-started.sh" {
		t.Fatal("hook not configured")
	}
	a := basePool()
	a.Hook = &PoolHook{Env: pulumi.StringMap{"RUNNER_GATE_URL": pulumi.String("http://runner-gate-agent.arc-systems.svc:8080")}}
	if env(t, container(t, podTemplate(a), "runner"))["RUNNER_GATE_URL"] == "" {
		t.Fatal("hook env not passed to the runner")
	}
}

func TestHookFiles(t *testing.T) {
	files, err := hookFiles(PoolHook{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if files[jobStartedHook] != "#!/bin/bash\nset -euo pipefail\n/etc/arc-hooks/reject-forks.sh\n" || files["reject-forks.sh"] == "" {
		t.Fatalf("default hook: %q", files[jobStartedHook])
	}
	files, err = hookFiles(PoolHook{RejectForks: bp(false), Script: sp("#!/bin/sh\nexit 0\n"), Files: map[string]string{"allowed-actors": "christhomas\n"}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := files["reject-forks.sh"]; ok || files["custom.sh"] == "" || files["allowed-actors"] != "christhomas\n" {
		t.Fatalf("files %v", files)
	}
	if files[jobStartedHook] != "#!/bin/bash\nset -euo pipefail\n/etc/arc-hooks/custom.sh\n" {
		t.Fatalf("hook %q", files[jobStartedHook])
	}
	for _, bad := range []string{jobStartedHook, "reject-forks.sh", "custom.sh", "../x", "a/b"} {
		if _, err := hookFiles(PoolHook{Files: map[string]string{bad: ""}}, false); err == nil {
			t.Errorf("file name %q accepted", bad)
		}
	}
}

func TestCheckPool(t *testing.T) {
	ok := basePool()
	ok.App = AppInput(GitHubAppArgs{AppID: pulumi.String("1"), InstallationID: pulumi.String("2"), PrivateKey: stringInput("k")})
	if err := checkPool(ok); err != nil {
		t.Fatal(err)
	}
	for name, credential := range map[string]PoolArgs{
		"App": ok,
		"PAT": {ID: ok.ID, ConfigURL: ok.ConfigURL, ScaleSetName: ok.ScaleSetName, Token: stringInput("t")},
	} {
		credential.RunnerGroup = &RunnerGroup{Name: "ryzen"}
		if err := checkPool(credential); err != nil {
			t.Errorf("runner group with %s: %v", name, err)
		}
	}
	cases := map[string]func(*PoolArgs){
		"no credential":          func(a *PoolArgs) { a.App = nil },
		"both credentials":       func(a *PoolArgs) { a.Token = stringInput("t") },
		"bad id":                 func(a *PoolArgs) { a.ID = "Acme_Runners" },
		"bad url":                func(a *PoolArgs) { a.ConfigURL = "https://gitlab.com/acme" },
		"label without machine":  func(a *PoolArgs) { a.ScaleSetName = "linux-x64" },
		"antimatter-style label": func(a *PoolArgs) { a.ScaleSetName = "ryzen-linux-x64-kvm" },
		"max below min":          func(a *PoolArgs) { a.MinRunners, a.MaxRunners = ip(3), ip(2) },
		"group without a credential": func(a *PoolArgs) {
			a.App, a.RunnerGroup = nil, &RunnerGroup{Name: "ryzen"}
		},
		"group with a repository URL": func(a *PoolArgs) {
			a.ConfigURL, a.RunnerGroup = "https://github.com/acme/repo", &RunnerGroup{Name: "ryzen"}
		},
		"reserved hook file": func(a *PoolArgs) { a.Hook = &PoolHook{Files: map[string]string{"custom.sh": ""}} },
		"agent start below minRunners": func(a *PoolArgs) {
			a.MinRunners, a.MaxRunners, a.MaxRunnersAgent = ip(3), ip(2), &PoolMaxRunnersAgent{Enabled: bp(true)}
		},
		"tool layer by tag":         func(a *PoolArgs) { a.ToolLayers = map[string]string{"rust": "rust:1.95.0"} },
		"tool layer with a capital": func(a *PoolArgs) { a.ToolLayers = map[string]string{"Rust": "rust@sha256:00"} },
		"tool layers alike but '.'": func(a *PoolArgs) {
			a.ToolLayers = map[string]string{"rust-1.95": "rust@sha256:00", "rust-1-95": "rust@sha256:00"}
		},
		"empty blockio class":        func(a *PoolArgs) { a.BlockioClass = sp("") },
		"blockio class with a space": func(a *PoolArgs) { a.BlockioClass = sp("runner cap") },
		"slot without a domain": func(a *PoolArgs) {
			a.Slots = &PoolSlots{Enabled: bp(true), ResourceName: sp("slot")}
		},
		"slot in kubernetes.io": func(a *PoolArgs) {
			a.Slots = &PoolSlots{Enabled: bp(true), ResourceName: sp("kubernetes.io/slot")}
		},
		"slot that is also a device": func(a *PoolArgs) {
			a.Slots = &PoolSlots{Enabled: bp(true), ResourceName: sp("devic.es/kvm")}
			a.Devices = map[string]string{"devic.es/kvm": "1"}
		},
	}
	for name, mutate := range cases {
		a := ok
		mutate(&a)
		if err := checkPool(a); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	withSlots := ok
	withSlots.Slots = &PoolSlots{Enabled: bp(true)}
	if err := checkPool(withSlots); err != nil {
		t.Errorf("default slot resource refused: %v", err)
	}
	for _, label := range []string{"ryzen-linux-x64", "vps-linux-x64", "macbook-macos-arm64", "ryzen-windows-arm64", "antimatter-vps-linux-x64"} {
		a := ok
		a.ScaleSetName = label
		if err := checkPool(a); err != nil {
			t.Errorf("%s refused: %v", label, err)
		}
	}
}

// gateClaim sets RUNNER_GATE_URL from the URL or the agent's namespace, over anything the pool or its
// hook set; without it the variable is the pool's own business.
func TestGateClaimSetsTheClaimURL(t *testing.T) {
	for name, c := range map[string]struct {
		claim PoolGateClaim
		want  string
	}{
		"url":               {PoolGateClaim{URL: pulumi.StringPtr("http://gate.example:9000")}, "http://gate.example:9000"},
		"url with a slash":  {PoolGateClaim{URL: pulumi.StringPtr("http://gate.example:9000/")}, "http://gate.example:9000"},
		"agent namespace":   {PoolGateClaim{AgentNamespace: pulumi.StringPtr("arc-systems")}, "http://runner-gate-agent.arc-systems.svc:8080"},
		"another namespace": {PoolGateClaim{AgentNamespace: pulumi.StringPtr("gate")}, "http://runner-gate-agent.gate.svc:8080"},
	} {
		a := basePool()
		a.GateClaim = &c.claim
		a.Env = pulumi.StringMap{"RUNNER_GATE_URL": pulumi.String("http://pool-env")}
		a.Hook = &PoolHook{Env: pulumi.StringMap{"RUNNER_GATE_URL": pulumi.String("http://hook-env")}}
		if got := env(t, container(t, podTemplate(a), "runner"))["RUNNER_GATE_URL"]; got != c.want {
			t.Errorf("%s: RUNNER_GATE_URL %q, want %q", name, got, c.want)
		}
	}
	if _, ok := env(t, container(t, podTemplate(basePool()), "runner"))["RUNNER_GATE_URL"]; ok {
		t.Fatal("no gateClaim: no claim URL")
	}
}

func TestGateClaimHookFiles(t *testing.T) {
	files, err := hookFiles(PoolHook{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if files[jobStartedHook] != "#!/bin/bash\nset -euo pipefail\n/etc/arc-hooks/reject-forks.sh\n/etc/arc-hooks/gate-claim.sh\n" ||
		!strings.Contains(files["gate-claim.sh"], "# Claim this job's reservation.") {
		t.Fatalf("hook %q", files[jobStartedHook])
	}
	files, err = hookFiles(PoolHook{RejectForks: bp(false), Script: sp("#!/bin/sh\n")}, true)
	if err != nil {
		t.Fatal(err)
	}
	if files[jobStartedHook] != "#!/bin/bash\nset -euo pipefail\n/etc/arc-hooks/gate-claim.sh\n/etc/arc-hooks/custom.sh\n" {
		t.Fatalf("hook %q", files[jobStartedHook])
	}
	if _, err := hookFiles(PoolHook{Files: map[string]string{"gate-claim.sh": ""}}, true); err == nil {
		t.Fatal("with gateClaim the name is the plugin's")
	}
	// A pool that mounts its own copy, without gateClaim, keeps working.
	own, err := hookFiles(PoolHook{Files: map[string]string{"gate-claim.sh": "mine"}}, false)
	if err != nil || own["gate-claim.sh"] != "mine" || strings.Contains(own[jobStartedHook], "gate-claim.sh") {
		t.Fatalf("err %v, files %v", err, own)
	}
}

// The runners' egress policy has to let them reach the agent they claim from.
func TestGateClaimNamespaceIsTheNetworkPolicysDefault(t *testing.T) {
	a := basePool()
	a.NetworkPolicy = &PoolNetworkPolicy{}
	if got := poolNetworkPolicy(a).GateAgentNamespace; got != nil {
		t.Fatalf("no gateClaim: %v", got)
	}
	a.GateClaim = &PoolGateClaim{AgentNamespace: pulumi.StringPtr("gate")}
	if got := knownStringPtr(poolNetworkPolicy(a).GateAgentNamespace); got == nil || *got != "gate" {
		t.Fatalf("gate agent namespace %v", got)
	}
	if a.NetworkPolicy.GateAgentNamespace != nil {
		t.Fatal("the caller's args were changed")
	}
	a.NetworkPolicy.GateAgentNamespace = pulumi.StringPtr("elsewhere")
	if got := knownStringPtr(poolNetworkPolicy(a).GateAgentNamespace); got == nil || *got != "elsewhere" {
		t.Fatalf("an explicit namespace wins: %v", got)
	}
}

func TestCheckGateClaim(t *testing.T) {
	ok := basePool()
	ok.Token = stringInput("t")
	for name, claim := range map[string]PoolGateClaim{
		"url":             {URL: pulumi.StringPtr("https://gate.example")},
		"agent namespace": {AgentNamespace: pulumi.StringPtr("arc-systems")},
	} {
		a := ok
		a.GateClaim = &claim
		if err := checkPool(a); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	for name, claim := range map[string]PoolGateClaim{
		"neither":            {},
		"empty strings":      {URL: pulumi.StringPtr(""), AgentNamespace: pulumi.StringPtr("")},
		"both":               {URL: pulumi.StringPtr("http://gate:8080"), AgentNamespace: pulumi.StringPtr("arc-systems")},
		"url without host":   {URL: pulumi.StringPtr("http://")},
		"url without scheme": {URL: pulumi.StringPtr("gate:8080")},
		"url with a query":   {URL: pulumi.StringPtr("http://gate:8080?x=1")},
		"bad namespace":      {AgentNamespace: pulumi.StringPtr("Arc.Systems")},
	} {
		a := ok
		a.GateClaim = &claim
		if err := checkPool(a); err == nil || !strings.Contains(err.Error(), "gateClaim") {
			t.Errorf("%s: %v", name, err)
		}
	}
	reserved := ok
	reserved.GateClaim = &PoolGateClaim{AgentNamespace: pulumi.StringPtr("arc-systems")}
	reserved.Hook = &PoolHook{Files: map[string]string{"gate-claim.sh": ""}}
	if err := checkPool(reserved); err == nil {
		t.Error("a hook file over the claim script: accepted")
	}
}

func TestScaleSetValues(t *testing.T) {
	a := basePool()
	a.MaxRunners = ip(4)
	v := scaleSetValues(a, "arc-github", "ryzen")
	if v["githubConfigUrl"] != "https://github.com/acme" || v["githubConfigSecret"] != "arc-github" ||
		v["runnerScaleSetName"] != "ryzen-linux-x64" || v["runnerGroup"] != "ryzen" || v["minRunners"] != 0 || v["maxRunners"] != 4 {
		t.Fatalf("values %v", v)
	}
	if _, ok := scaleSetValues(basePool(), "s", "")["runnerGroup"]; ok {
		t.Fatal("no group means the Default group, so the key is left out")
	}
	if _, ok := v["containerMode"]; ok {
		t.Fatal("no containerMode: the sidecar is ours, not the chart's dind")
	}
}

func TestMaxRunnersStaysDeclaredUnlessTheAgentOwnsIt(t *testing.T) {
	for _, agent := range []*PoolMaxRunnersAgent{nil, {}, {Enabled: bp(false)}} {
		a := basePool()
		a.MaxRunners = ip(6)
		a.MaxRunnersAgent = agent
		v := scaleSetValues(a, "s", "")
		if v["maxRunners"] != 6 || has(t, v, "resourceMeta") {
			t.Fatalf("agent %+v: values %v, want the declared maxRunners and no marker", agent, v)
		}
	}
}

// With the agent, maxRunners is only where a new scale set starts: no floor of its own, no ceiling
// annotation, nothing that caps the agent.
func TestTheAgentStartsAPoolAtMaxRunnersWithNoCap(t *testing.T) {
	for _, tc := range []struct {
		name     string
		min, max *int
		wantMax  int
	}{
		{"default", nil, nil, 1},
		{"default below minRunners", ip(2), nil, 2},
		{"declared", nil, ip(6), 6},
		{"start at minRunners", ip(3), ip(3), 3},
	} {
		a := basePool()
		a.MinRunners, a.MaxRunners = tc.min, tc.max
		a.MaxRunnersAgent = &PoolMaxRunnersAgent{Enabled: bp(true)}
		if err := checkPool(withApp(a)); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		v := scaleSetValues(a, "s", "")
		if v["maxRunners"] != tc.wantMax {
			t.Errorf("%s: maxRunners %v, want the start value %d", tc.name, v["maxRunners"], tc.wantMax)
		}
		annotations := get(t, v, "resourceMeta", "autoscalingRunnerSet", "annotations").(map[string]any)
		if !reflect.DeepEqual(annotations, map[string]any{maxRunnersAgentAnnotation: "true"}) {
			t.Errorf("%s: annotations %v, want only the agent's marker", tc.name, annotations)
		}
	}
}

func withApp(a PoolArgs) PoolArgs {
	a.App = AppInput(GitHubAppArgs{AppID: pulumi.String("1"), InstallationID: pulumi.String("2"), PrivateKey: stringInput("k")})
	return a
}

func TestNetworkPolicy(t *testing.T) {
	spec := networkPolicySpec(PoolNetworkPolicy{Allow: []NetworkAllow{{PodLabels: map[string]string{"app": "runner-gate-agent"}, Ports: []int{8080}}}})
	internet := get(t, spec, "egress", 1, "to", 0, "ipBlock").(map[string]any)
	if internet["cidr"] != "0.0.0.0/0" || len(internet["except"].([]any)) != 5 {
		t.Fatalf("internet rule %v", internet)
	}
	agent := get(t, spec, "egress", 2).(map[string]any)
	if get(t, agent, "to", 0, "podSelector", "matchLabels", "app") != "runner-gate-agent" || get(t, agent, "ports", 0, "port") != float64(8080) {
		t.Fatalf("exception %v", agent)
	}
	if _, err := toNetworkPolicySpec(spec, pulumi.String(defaultGateAgentNamespace)); err != nil {
		t.Fatal(err)
	}
	open := networkPolicySpec(PoolNetworkPolicy{BlockPrivate: bp(false)})
	if has(t, get(t, open, "egress", 1, "to", 0, "ipBlock"), "except") {
		t.Fatal("blockPrivate false must not block private ranges")
	}
}

func toStrings(v []any) []string {
	out := make([]string, len(v))
	for i, s := range v {
		out[i] = s.(string)
	}
	return out
}

// gnuSedPath is a directory whose sed is GNU sed, as in the podman image the wrapper runs in. BSD
// sed (macOS) reads `-i -E` as a backup suffix, so the test would exercise the wrong program.
func gnuSedPath(t *testing.T, dir string) string {
	t.Helper()
	if exec.Command("sed", "--version").Run() == nil {
		return dir
	}
	gsed, err := exec.LookPath("gsed")
	if err != nil {
		t.Skip("GNU sed is not installed")
	}
	bin := filepath.Join(dir, "gnu")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gsed, filepath.Join(bin, "sed")); err != nil {
		t.Fatal(err)
	}
	return bin
}

// A pool's job environment reaches every job, and cannot override what the runner itself depends on.
func TestPoolEnvIsEveryJobsDefault(t *testing.T) {
	a := basePool()
	a.Env = pulumi.ToStringMap(map[string]string{"GOMAXPROCS": "2", "FLTH_RESOURCE_PROFILE": "low", "DOCKER_HOST": "tcp://elsewhere"})
	e := env(t, container(t, podTemplate(a), "runner"))
	if e["GOMAXPROCS"] != "2" || e["FLTH_RESOURCE_PROFILE"] != "low" {
		t.Fatalf("env %v", e)
	}
	if e["DOCKER_HOST"] != "unix:///run/docker/docker.sock" {
		t.Fatalf("a pool overrode DOCKER_HOST: %v", e["DOCKER_HOST"])
	}
}

// blockioClass is one pod annotation, so containerd gives the class to every container in the pod:
// the runner and the podman sidecar alike. Without it the template has no metadata at all.
func TestBlockioClassIsOnePodAnnotation(t *testing.T) {
	if has(t, podTemplate(basePool()), "metadata") {
		t.Fatal("no annotations unless a blockio class is asked for")
	}
	a := basePool()
	a.BlockioClass = sp("runner")
	if got := get(t, podTemplate(a), "metadata", "annotations", "blockio.resources.beta.kubernetes.io/pod"); got != "runner" {
		t.Fatalf("pod annotation = %v, want runner", got)
	}
	for _, name := range []string{"runner", "docker"} {
		if has(t, container(t, podTemplate(a), name), "resources", "limits", "blkio") {
			t.Fatalf("%s: the class is the pod's, not a container resource", name)
		}
	}
	a.App = AppInput(GitHubAppArgs{AppID: pulumi.String("1"), InstallationID: pulumi.String("2"), PrivateKey: stringInput("k")})
	for _, class := range []string{"runner", "Runner_Read-Cap.1", "x"} {
		a.BlockioClass = sp(class)
		if err := checkPool(a); err != nil {
			t.Errorf("blockio class %q refused: %v", class, err)
		}
	}
}

func TestPriorityClassIsOptional(t *testing.T) {
	if has(t, podTemplate(basePool()), "spec", "priorityClassName") {
		t.Fatal("no priority class unless asked")
	}
	a := basePool()
	a.PriorityClassName = sp("ci-runner")
	if get(t, podTemplate(a), "spec", "priorityClassName") != "ci-runner" {
		t.Fatal("priorityClassName not applied")
	}
}

func TestAMergePoolNameIsAccepted(t *testing.T) {
	for name, ok := range map[string]bool{
		"ryzen-linux-x64": true, "ryzen-linux-x64-merge": true, "vps-s2-linux-x64": true, "ryzen-windows-x64-merge": true,
		"ryzen-linux-x64-pr": false, "ryzen-linux": false, "ryzen-linux-x64-merge-merge": false,
	} {
		if got := scaleSetPattern.MatchString(name); got != ok {
			t.Errorf("%s: %t, want %t", name, got, ok)
		}
	}
}

// A tool layer is an image volume mounted read-only in both containers at the same path, its volume
// named without the dots a volume name cannot have.
func TestToolLayersAreImageVolumesInBothContainers(t *testing.T) {
	a := basePool()
	a.ToolLayers = map[string]string{"rust-1.95.0": "ghcr.io/acme/tool-rust@sha256:aa", "cargo-tools": "ghcr.io/acme/cargo-tools@sha256:bb"}
	tpl := podTemplate(a)
	var found []string
	for _, v := range get(t, tpl, "spec", "volumes").([]any) {
		v := v.(map[string]any)
		if img, ok := v["image"].(map[string]any); ok {
			found = append(found, v["name"].(string)+"="+img["reference"].(string)+","+img["pullPolicy"].(string))
		}
	}
	want := []string{"tool-cargo-tools=ghcr.io/acme/cargo-tools@sha256:bb,IfNotPresent", "tool-rust-1-95-0=ghcr.io/acme/tool-rust@sha256:aa,IfNotPresent"}
	if !slices.Equal(found, want) {
		t.Fatalf("image volumes = %v, want %v", found, want)
	}
	for _, name := range []string{"runner", "docker"} {
		var mounts []string
		for _, m := range container(t, tpl, name)["volumeMounts"].([]any) {
			m := m.(map[string]any)
			if strings.HasPrefix(m["name"].(string), "tool-") {
				mounts = append(mounts, fmt.Sprintf("%s:%s:%v", m["name"], m["mountPath"], m["readOnly"]))
			}
		}
		if want := []string{"tool-cargo-tools:/opt/tool-layers/cargo-tools:true", "tool-rust-1-95-0:/opt/tool-layers/rust-1.95.0:true"}; !slices.Equal(mounts, want) {
			t.Fatalf("%s mounts = %v, want %v", name, mounts, want)
		}
	}
	cmd := container(t, tpl, "runner")["command"].([]any)[2].(string)
	if !strings.Contains(cmd, toolLayerLinkScript+"for i in") {
		t.Fatalf("the runner does not link its tool layers before it starts: %s", cmd)
	}
	if strings.Contains(container(t, podTemplate(basePool()), "runner")["command"].([]any)[2].(string), "tool-layers") {
		t.Fatal("a pool without tool layers links them")
	}
	a.App = AppInput(GitHubAppArgs{AppID: pulumi.String("1"), InstallationID: pulumi.String("2"), PrivateKey: stringInput("k")})
	if err := checkPool(a); err != nil {
		t.Fatalf("tool layers refused: %v", err)
	}
	for _, v := range get(t, podTemplate(basePool()), "spec", "volumes").([]any) {
		if _, ok := v.(map[string]any)["image"]; ok {
			t.Fatal("an image volume without tool layers")
		}
	}
}

// The rustup shim leaves a layer's toolchain linked when it has what a command adds, and swaps the link
// for a writable copy when it lacks a component or target.
func TestRustupShimCopiesAToolchainOnlyForWhatItLacks(t *testing.T) {
	dir := t.TempDir()
	layers, home := filepath.Join(dir, "layers"), filepath.Join(dir, "home")
	tc := filepath.Join(layers, "rust", "rustup", "toolchains", "1.95.0-x86_64-unknown-linux-gnu")
	if err := os.MkdirAll(filepath.Join(tc, "lib", "rustlib"), 0o755); err != nil {
		t.Fatal(err)
	}
	components := "rustc-x86_64-unknown-linux-gnu\nclippy-preview-x86_64-unknown-linux-gnu\nllvm-tools-preview-x86_64-unknown-linux-gnu\nrust-std-wasm32-unknown-unknown\n"
	if err := os.WriteFile(filepath.Join(tc, "lib", "rustlib", "components"), []byte(components), 0o644); err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real-rustup")
	if err := os.WriteFile(real, []byte("#!/bin/sh\necho \"real $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "rustup")
	body := strings.ReplaceAll(strings.ReplaceAll(rustupShim, toolLayersDir, layers), "@REAL@", real)
	if err := os.WriteFile(shim, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, ".rustup", "toolchains", "1.95.0-x86_64-unknown-linux-gnu")
	for _, c := range []struct {
		args   []string
		copied bool
	}{
		{[]string{"toolchain", "install", "1.95.0", "--profile", "minimal"}, false},
		{[]string{"target", "add", "wasm32-unknown-unknown"}, false},
		{[]string{"component", "add", "clippy", "llvm-tools-preview"}, false},
		{[]string{"toolchain", "install", "1.95.0", "--target", "wasm32-unknown-unknown", "--component", "clippy,llvm-tools"}, false},
		{[]string{"toolchain", "install", "1.95.0", "--component", "clippy,rustfmt"}, true},
		{[]string{"target", "add", "--toolchain", "1.95.0", "aarch64-apple-darwin"}, true},
		{[]string{"toolchain", "install", "1.95.0", "--target=x86_64-pc-windows-gnullvm"}, true},
	} {
		os.RemoveAll(home)
		if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(tc, link); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", append([]string{shim}, c.args...)...)
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "real "+strings.Join(c.args, " ")) {
			t.Fatalf("%v: %v %s", c.args, err, out)
		}
		fi, err := os.Lstat(link)
		if err != nil {
			t.Fatalf("%v: %v", c.args, err)
		}
		if copied := fi.Mode()&os.ModeSymlink == 0; copied != c.copied {
			t.Fatalf("%v: copied = %v, want %v (%s)", c.args, copied, c.copied, out)
		}
		if c.copied {
			if _, err := os.Stat(filepath.Join(link, "lib", "rustlib", "components")); err != nil {
				t.Fatalf("%v: the copy lacks the toolchain: %v", c.args, err)
			}
		}
	}
}
