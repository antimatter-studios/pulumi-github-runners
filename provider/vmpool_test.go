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

func TestVMPoolIsALauncherWithAFixedGuaranteedShare(t *testing.T) {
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
	for _, kind := range []string{"requests", "limits"} {
		res := get(t, tpl, "spec", "containers", 0, "resources", kind).(map[string]any)
		if res["cpu"] != "4" || res["memory"] != "7168Mi" || res["devic.es/kvm"] != "1" {
			t.Fatalf("%s: want 4 CPUs, 6144+1024 MiB and the KVM device, got %v", kind, res)
		}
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
	if env["name"] != "FSWTH_GUEST_ENV" {
		t.Fatalf("env: %v", env)
	}
	var guest map[string]string
	if err := json.Unmarshal([]byte(env["value"].(string)), &guest); err != nil {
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
		"maxRunnersAgent": func(a *PoolArgs) {
			a.MaxRunnersAgent = &PoolMaxRunnersAgent{Enabled: bp(true)}
		},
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
