package pipelinerunners

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A trimmed profile shaped like podman 6.1.3's /usr/share/containers/seccomp.json: io_pgetevents is
// refused with EPERM among other calls, and refused again on its own, as an arch-specific rule.
const podmanLikeSeccomp = `{
 "defaultAction": "SCMP_ACT_ERRNO",
 "defaultErrnoRet": 38,
 "archMap": [{"architecture": "SCMP_ARCH_X86_64", "subArchitectures": ["SCMP_ARCH_X86", "SCMP_ARCH_X32"]}],
 "syscalls": [
  {"names": ["bdflush", "io_pgetevents", "io_pgetevents_time64", "userfaultfd"], "action": "SCMP_ACT_ERRNO", "errnoRet": 1},
  {"names": ["io_getevents", "io_setup", "io_submit", "read"], "action": "SCMP_ACT_ALLOW"},
  {"names": ["io_pgetevents"], "action": "SCMP_ACT_ERRNO", "errnoRet": 1, "includes": {"arches": ["s390x"]}},
  {"names": ["ptrace"], "action": "SCMP_ACT_ALLOW", "includes": {"minKernel": "4.8"}}
 ]
}`

type seccompRule struct {
	Names    []string        `json:"names"`
	Action   string          `json:"action"`
	ErrnoRet *int            `json:"errnoRet,omitempty"`
	Includes json.RawMessage `json:"includes,omitempty"`
}

type seccompProfile struct {
	DefaultAction   string        `json:"defaultAction"`
	DefaultErrnoRet int           `json:"defaultErrnoRet"`
	ArchMap         any           `json:"archMap"`
	Syscalls        []seccompRule `json:"syscalls"`
}

// actions maps every syscall name to the actions of the rules that name it, in rule order.
func (p seccompProfile) actions() map[string][]string {
	out := map[string][]string{}
	for _, r := range p.Syscalls {
		for _, n := range r.Names {
			out[n] = append(out[n], r.Action)
		}
	}
	return out
}

func readProfile(t *testing.T, path string) seccompProfile {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var p seccompProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("%s is not a seccomp profile: %v", path, err)
	}
	return p
}

// checkOnlyPgeteventsChanged fails unless after is before with io_pgetevents and
// io_pgetevents_time64 allowed, and every other call's rules as they were.
func checkOnlyPgeteventsChanged(t *testing.T, before, after seccompProfile) {
	t.Helper()
	if after.DefaultAction != before.DefaultAction || after.DefaultErrnoRet != before.DefaultErrnoRet || !reflect.DeepEqual(after.ArchMap, before.ArchMap) {
		t.Fatalf("the defaults changed: %+v -> %+v", before, after)
	}
	b, a := before.actions(), after.actions()
	for _, n := range []string{"io_pgetevents", "io_pgetevents_time64"} {
		if got := a[n]; len(got) != 1 || got[0] != "SCMP_ACT_ALLOW" {
			t.Errorf("%s: rules %v, want only SCMP_ACT_ALLOW", n, got)
		}
		delete(a, n)
		delete(b, n)
	}
	for n, acts := range b {
		if strings.Join(a[n], ",") != strings.Join(acts, ",") {
			t.Errorf("%s: rules %v became %v", n, acts, a[n])
		}
	}
	for n := range a {
		if _, ok := b[n]; !ok {
			t.Errorf("%s: a new rule", n)
		}
	}
	for _, r := range after.Syscalls {
		if len(r.Names) == 0 {
			t.Errorf("an empty rule is left: %+v", r)
		}
	}
}

func writeScript(t *testing.T) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "seccomp-allow-pgetevents")
	if err := os.WriteFile(script, []byte(podmanFiles(nil, defaultClusterDomain)["seccomp-allow-pgetevents"]), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func needPython(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is not installed")
	}
}

// Debian 13's libaio makes io_getevents with no timeout the io_pgetevents syscall, and podman's
// profile refused it with EPERM: `bcachefs format` in a job's container died with
// "io_getevents() error: Operation not permitted" (rust-fs-bcachefs run 46193715463). Every container
// the sidecar starts gets the profile the sidecar writes before podman starts.
func TestPodmanContainersGetTheProfileTheSidecarWrites(t *testing.T) {
	f := podmanFiles(nil, defaultClusterDomain)
	if !strings.Contains(f["containers.conf"], "[containers]\n") || !strings.Contains(f["containers.conf"], `seccomp_profile = "`+podmanSeccompProfile+`"`) {
		t.Fatalf("containers.conf must name %s:\n%s", podmanSeccompProfile, f["containers.conf"])
	}
	if !strings.HasPrefix(f["seccomp-allow-pgetevents"], "#!/usr/bin/env python3\n") {
		t.Fatal("seccomp-allow-pgetevents runs as an executable from the podman ConfigMap")
	}
	cmd := strings.Join(toStrings(container(t, podTemplate(basePool()), "docker")["command"].([]any)), " ")
	step := strings.Index(cmd, podmanSeccompStep())
	if step < 0 || step > strings.Index(cmd, "exec podman system service") {
		t.Fatalf("the sidecar must write the seccomp profile before podman starts: %s", cmd)
	}
	if !strings.Contains(podmanSeccompStep(), podmanConfigDir+"/seccomp-allow-pgetevents "+podmanDefaultSeccomp+" "+podmanSeccompProfile) {
		t.Fatalf("the step must turn the image's profile into %s: %s", podmanSeccompProfile, podmanSeccompStep())
	}
}

func TestTheSeccompScriptAllowsIoPgeteventsAndNothingElse(t *testing.T) {
	needPython(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "seccomp.json")
	if err := os.WriteFile(src, []byte(podmanLikeSeccomp), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(dir, "run", "arc-podman", "seccomp.json")
	if out, err := exec.Command(writeScript(t), src, dst).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	before, after := readProfile(t, src), readProfile(t, dst)
	checkOnlyPgeteventsChanged(t, before, after)
	// The EPERM rule keeps its errno for the calls it still refuses.
	for _, r := range after.Syscalls {
		if strings.Contains(strings.Join(r.Names, ","), "userfaultfd") && (r.ErrnoRet == nil || *r.ErrnoRet != 1) {
			t.Errorf("userfaultfd's rule lost its errno: %+v", r)
		}
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("the temporary file is left: %v", err)
	}
}

// podman starts no container when the profile containers.conf names is missing ("opening seccomp
// profile failed"), so when the script fails the step puts the default profile there unchanged.
func TestTheSeccompStepFallsBackToTheDefaultProfile(t *testing.T) {
	needPython(t)
	dir := t.TempDir()
	confDir := filepath.Join(dir, "conf")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "seccomp-allow-pgetevents"), []byte(podmanSeccompScript), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "seccomp.json")
	dst := filepath.Join(dir, "run", "arc-podman", "seccomp.json")
	step := strings.NewReplacer(podmanConfigDir, confDir, podmanDefaultSeccomp, src, podmanSeccompProfile, dst, "/run/arc-podman", filepath.Dir(dst)).Replace(podmanSeccompStep())

	for name, content := range map[string]string{
		"a profile the script reads": podmanLikeSeccomp,
		"a profile it cannot parse":  `{"defaultAction": "SCMP_ACT_ERRNO", "syscalls": "not a list"}`,
	} {
		t.Run(name, func(t *testing.T) {
			os.RemoveAll(filepath.Join(dir, "run"))
			if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := exec.Command("sh", "-c", step+"echo next").CombinedOutput()
			if err != nil || !strings.HasSuffix(string(out), "next\n") {
				t.Fatalf("the step must never stop the sidecar's start: %v: %s", err, out)
			}
			got, err := os.ReadFile(dst)
			if err != nil {
				t.Fatalf("no profile at %s: %v", dst, err)
			}
			if content != podmanLikeSeccomp {
				if string(got) != content || !strings.Contains(string(out), "seccomp-allow-pgetevents failed") {
					t.Fatalf("want the default profile unchanged and a warning; got %s, output %s", got, out)
				}
				return
			}
			checkOnlyPgeteventsChanged(t, readProfile(t, src), readProfile(t, dst))
		})
	}
}

// The script against the pinned podman image's own profile, in that image's python3.
func TestTheSeccompScriptOnThePinnedPodmanImage(t *testing.T) {
	if testing.Short() || exec.Command("docker", "info").Run() != nil {
		t.Skip("Docker is not available")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "seccomp-allow-pgetevents"), []byte(podmanSeccompScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("docker", "run", "--rm", "-v", dir+":/out", "--entrypoint", "sh", DefaultPodmanImage, "-c",
		"cp "+podmanDefaultSeccomp+" /out/default.json && /out/seccomp-allow-pgetevents "+podmanDefaultSeccomp+" /out/run/seccomp.json && chmod -R a+rwX /out").CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	before, after := readProfile(t, filepath.Join(dir, "default.json")), readProfile(t, filepath.Join(dir, "run", "seccomp.json"))
	if acts := before.actions()["io_pgetevents"]; len(acts) == 0 || acts[0] != "SCMP_ACT_ERRNO" {
		t.Logf("the pinned image's profile no longer refuses io_pgetevents (%v); the script may be unneeded", acts)
	}
	checkOnlyPgeteventsChanged(t, before, after)
}
