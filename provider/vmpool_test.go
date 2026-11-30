package pipelinerunners

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const testVMImage = "ghcr.io/antimatter-studios/fswth-vm-runner:abc@sha256:" +
	"0000000000000000000000000000000000000000000000000000000000000000"

func vmPool() PoolArgs {
	a := basePool()
	a.ScaleSetName = "ryzen-windows-x64"
	a.Token = stringInput("t")
	a.MinRunners, a.MaxRunners = ip(2), ip(2)
	a.Devices = map[string]string{"devic.es/kvm": "1"}
	a.VM = &PoolVM{Image: testVMImage, BasePath: "/var/lib/fswth/x64/current"}
	return a
}

func TestVMPoolIsALauncherWithSmallRequestsAndAGuestSizedLimit(t *testing.T) {
	tpl := podTemplate(vmPool())
	containers := get(t, tpl, "spec", "containers").([]any)
	if len(containers) != 1 {
		t.Fatalf("a vm pool has only the launcher, got %d containers", len(containers))
	}
	if get(t, tpl, "spec", "containers", 0, "name") != "runner" {
		t.Fatal("ARC hands the JIT configuration to the container named runner")
	}
	if get(t, tpl, "spec", "containers", 0, "image") != testVMImage {
		t.Fatal("the launcher image")
	}
	req := get(t, tpl, "spec", "containers", 0, "resources", "requests").(map[string]any)
	if req["cpu"] != "250m" || req["memory"] != "512Mi" || req["devic.es/kvm"] != "1" {
		t.Fatalf("requests: want the small defaults and the KVM device, got %v", req)
	}
	lim := get(t, tpl, "spec", "containers", 0, "resources", "limits").(map[string]any)
	if lim["memory"] != "7168Mi" || lim["devic.es/kvm"] != "1" {
		t.Fatalf("limits: want the guest's 6144 MiB + 1024 and the KVM device, got %v", lim)
	}
	if _, ok := lim["cpu"]; ok {
		t.Fatalf("limits: no CPU limit, as for the Linux runners, got %v", lim)
	}
	args := get(t, tpl, "spec", "containers", 0, "args").([]any)
	joined := make([]string, len(args))
	for i, arg := range args {
		joined[i] = arg.(string)
	}
	want := "--cpus 4 --memory-mib 6144 --timeout 21600 --hooks /etc/arc-hooks --env-json FSWTH_GUEST_ENV"
	if strings.Join(joined, " ") != want {
		t.Fatalf("args: %v", joined)
	}
	if get(t, tpl, "spec", "volumes", 2, "hostPath", "path") != "/var/lib/fswth/x64/current" {
		t.Fatal("the base is the node's published copy")
	}
	if get(t, tpl, "spec", "containers", 0, "volumeMounts", 2, "readOnly") != true {
		t.Fatal("the base is mounted read-only")
	}
	if get(t, tpl, "spec", "hostUsers") != false {
		t.Fatal("the launcher runs in a user namespace")
	}
}

func TestVMPoolHandsTheGuestTheJobEnvironmentAndClaimURL(t *testing.T) {
	a := vmPool()
	a.Env = pulumi.StringMap{"CARGO_BUILD_JOBS": pulumi.String("4")}
	a.GateClaim = &PoolGateClaim{AgentNamespace: pulumi.StringPtr("arc-systems")}
	env := get(t, podTemplate(a), "spec", "containers", 0, "env", 0).(map[string]any)
	ref, _ := env["valueFrom"].(map[string]any)["secretKeyRef"].(map[string]any)
	if env["name"] != "FSWTH_GUEST_ENV" || env["value"] != nil || ref["name"] != "vm-guest-env" || ref["key"] != "FSWTH_GUEST_ENV" {
		t.Fatalf("env: the guest environment comes from the pool's Secret, never the spec: %v", env)
	}
	raw, _ := json.Marshal(vmGuestEnvironment(a))
	var guest map[string]string
	if err := json.Unmarshal(raw, &guest); err != nil {
		t.Fatal(err)
	}
	if guest["CARGO_BUILD_JOBS"] != "4" || guest["RUNNER_GATE_URL"] != "http://runner-gate-agent.arc-systems.svc:8080" {
		t.Fatalf("guest env: %v", guest)
	}
}

func TestVMPoolHooksUseTheGuestsPaths(t *testing.T) {
	files, err := poolHookFiles(PoolHook{}, hookSteps{claim: true})
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range vmHookFiles(files) {
		if strings.Contains(content, "/etc/arc-hooks") || strings.Contains(content, "/home/runner/externals") {
			t.Fatalf("%s still names a container path:\n%s", name, content)
		}
	}
	started := vmHookFiles(files)[jobStartedHook]
	if !strings.Contains(started, "/c/fswth-hooks/reject-forks.sh") || !strings.Contains(started, "/c/fswth-hooks/"+gateClaimFile) {
		t.Fatalf("job-started.sh:\n%s", started)
	}
	if !strings.Contains(vmHookFiles(files)["reject-forks.sh"], "/c/actions-runner/externals/node") {
		t.Fatal("the fork check finds node in the guest's runner")
	}
}

func TestVMPoolRefusesContainerSettings(t *testing.T) {
	for name, change := range map[string]func(*PoolArgs){
		"cratesMirror": func(a *PoolArgs) { a.CratesMirror = &PoolCratesMirror{} },
		"memoryLimit":  func(a *PoolArgs) { a.MemoryLimit = sp("8Gi") },
		"image":        func(a *PoolArgs) { a.Image = sp("x") },
	} {
		a := vmPool()
		change(&a)
		if err := checkPool(a); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: want a refusal naming it, got %v", name, err)
		}
	}
	a := vmPool()
	a.VM.Image = "ghcr.io/antimatter-studios/fswth-vm-runner:latest"
	if err := checkPool(a); err == nil || !strings.Contains(err.Error(), "digest") {
		t.Errorf("unpinned image: %v", err)
	}
	if err := checkPool(vmPool()); err != nil {
		t.Errorf("a valid vm pool: %v", err)
	}
}

func TestVMPoolScalesWithTheAgentAndTakesItsRequests(t *testing.T) {
	a := vmPool()
	a.MaxRunnersAgent = &PoolMaxRunnersAgent{Enabled: bp(true)}
	a.VM.MemoryRequest, a.VM.CPURequest = sp("1Gi"), sp("1")
	if err := checkPool(a); err != nil {
		t.Fatalf("a vm pool may let the agent scale it and set its requests: %v", err)
	}
	req := get(t, podTemplate(a), "spec", "containers", 0, "resources", "requests").(map[string]any)
	if req["memory"] != "1Gi" || req["cpu"] != "1" {
		t.Fatalf("requests: want the pool's own, got %v", req)
	}
	for name, change := range map[string]func(*PoolVM){
		"vm.memoryRequest": func(v *PoolVM) { v.MemoryRequest = sp("8Gi") },
		"vm.cpuRequest":    func(v *PoolVM) { v.CPURequest = sp("lots") },
	} {
		b := vmPool()
		change(b.VM)
		if err := checkPool(b); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: want a refusal naming it, got %v", name, err)
		}
	}
}

func TestVMPoolKeepsTheGuestEnvironmentInASecret(t *testing.T) {
	a := vmPool()
	a.Env = pulumi.StringMap{"AWS_SECRET_ACCESS_KEY": pulumi.String("sekrit-value")}
	m := runPool(t, a)
	secret := m.find(t, "kubernetes:core/v1:Secret", "-guest-env")
	if obj(secret.inputs["metadata"])["name"].StringValue() != "vm-guest-env" {
		t.Fatalf("secret name: %v", secret.inputs["metadata"])
	}
	data := secret.inputs["stringData"]
	if prop := obj(data)["FSWTH_GUEST_ENV"]; !(data.IsSecret() || prop.IsSecret()) || !strings.Contains(allStrings(prop), "sekrit-value") {
		t.Fatalf("FSWTH_GUEST_ENV must hold the guest environment as a Pulumi secret: %v", data)
	}
	release := m.find(t, "kubernetes:helm.sh/v3:Release", "-scale-set")
	if strings.Contains(allStrings(release.inputs["values"]), "sekrit-value") {
		t.Fatal("the guest environment must not appear in the scale set's values")
	}
}
