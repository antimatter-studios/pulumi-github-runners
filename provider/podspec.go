package pipelinerunners

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Every value here comes from antimatter-vps (src/githubActionsRunners.ts), where each one was
// learned on a production cluster. The comments say what broke without it; keep them with the code.

// DefaultRunnerImage is GitHub's runner with the OS tools of GitHub's ubuntu-24.04 image baked in,
// built in github.com/antimatter-studios/actions-runner-image and pinned by digest. Pods used to
// apt-get those tools at start: 42-87 s a job, and on 2026-11-19 one apt-get update hung for 8h45m
// and its runner never registered. 31c1bb8 (actions-runner-image#7) also drops packages.microsoft.com
// as an apt source, whose 403s failed jobs on 2026-11-27 (antimatter-vps #203). f6e4647
// (actions-runner-image#9) adds gh, whose absence failed release jobs. 7ac1ab5
// (actions-runner-image#10) adds udev, kmod, fdisk and acl: without udevadm, KVM jobs failed in
// fs-linux-test-harness's ci-setup-linux.sh (rust-fs-ext4, 2026-11-28). d85760c
// (actions-runner-image#11) adds Ruby and lsof, which the harness's VM boot calls
// (`ruby: command not found` in fs-linux-test-harness run 46160731557), and the rest of the CLI
// tools GitHub's ubuntu-24.04 image has and CI scripts call without installing. f8eda1f
// (actions-runner-image#12) adds qemu-system-x86 and qemu-utils, which the harness's
// ci-setup-linux.sh apt-installs before every KVM job: on the I/O-starved Ryzen that dpkg run
// outlasted its 240 s limit and left dpkg locked or interrupted (rust-fs-erofs run 46193723244).
const DefaultRunnerImage = "ghcr.io/antimatter-studios/actions-runner:2.338.2-f8eda1f@sha256:45cd08946393074174d4b8117ea050887f20927c94c93787cf1d8a90f5394567"

// DefaultPodmanImage is the Docker-compatible API for jobs, as a sidecar.
const DefaultPodmanImage = "quay.io/podman/stable:v6.1.3@sha256:1d280cfab8e4cdaa221229c121f681c67463fbd82ad2fa6d13fdcf91c6fc747e"

const (
	dockerSocketDir = "/run/docker"
	hooksDir        = "/etc/arc-hooks"
	podmanConfigDir = "/etc/arc-podman"
	hooksConfigMap  = "arc-runner-hooks"
	podmanConfigMap = "arc-runner-podman"
	jobStartedHook  = "job-started.sh"
)

// podmanStorageConf: the kernel's own overlay. fuse-overlayfs would need /dev/fuse.
const podmanStorageConf = `[storage]
driver = "overlay"
[storage.options.overlay]
# The kernel's own overlay: fuse-overlayfs would need /dev/fuse.
mount_program = ""
`

// podmanContainersConf: no cgroups, because a user namespace cannot create them (the sidecar's own
// limits bound everything), and private namespaces per container, as Docker gives. The podman image
// defaults every namespace to "host", and then `docker run --hostname` fails ("cannot set hostname
// when running in the host UTS namespace") and containers share the pod's network. Containers get
// podmanSeccompProfile rather than the image's seccomp.json (podmanSeccompScript).
const podmanContainersConf = `[containers]
# A user namespace cannot create cgroups; the sidecar's own limits bound everything.
cgroups = "disabled"
# podman's own profile with io_pgetevents allowed, written when the sidecar starts.
seccomp_profile = "` + podmanSeccompProfile + `"
netns = "bridge"
utsns = "private"
ipcns = "private"
[engine]
cgroup_manager = "cgroupfs"
[engine.runtimes]
crun = ["/etc/arc-podman/crun"]
`

// crunWrapper is podman's OCI runtime: crun, minus the oomScoreAdj an exec asks for. The Docker API
// sets OomScoreAdj 0 on every container and podman passes it to each exec; lowering a score needs
// CAP_SYS_RESOURCE in the node's own user namespace, which hostUsers: false never has. Without this,
// every `docker exec`, health checks included, failed with "write to /proc/self/oom_score_adj:
// Permission denied".
const crunWrapper = `#!/bin/sh
prev=
for a in "$@"; do
    f=
    case "$a" in --process=*) f=${a#--process=} ;; esac
    [ "$prev" = --process ] && f=$a
    [ -n "$f" ] && [ -f "$f" ] && sed -i -E 's/,"oomScoreAdj":-?[0-9]+//; s/"oomScoreAdj":-?[0-9]+,?//' "$f"
    prev=$a
done
exec /usr/bin/crun "$@"
`

// stripDefaultACLsScript removes the default POSIX ACL from every directory under its arguments,
// top-down, so a directory made after the walk passed its parent inherits nothing.
//
// A directory with a default ACL hands it to everything created in it, and then the kernel ignores
// the creator's umask. On the Ryzen, k3s keeps its data (container layers and emptyDirs) under
// /mnt/storage, whose default ACL gives other r-x only, so every file a job's containers made lost
// other-write whatever mode was asked for. Dovecot binds its login socket 0666 for the unprivileged
// imap-login; it came out 0664 and every IMAP client got "connect(login) ... Permission denied",
// so rest-mail's e2e waited 180 s for a greeting that never came (2026-11-28). The VPS's disk has
// no default ACL, so there this does nothing.
const stripDefaultACLsScript = `#!/usr/bin/env python3
import os
import sys

for top in sys.argv[1:]:
    for path, _, _ in os.walk(top):
        try:
            os.removexattr(path, "system.posix_acl_default")
        except OSError:
            pass  # none set, or a filesystem without ACLs
`

// podmanDefaultSeccomp is the seccomp profile the podman image gives every container.
const podmanDefaultSeccomp = "/usr/share/containers/seccomp.json"

// podmanSeccompProfile is the profile the sidecar writes at start and containers.conf names. It is in
// the sidecar's own filesystem, because the ConfigMap is read-only and the profile is made from the
// image's, so it follows the image when the podman pin moves.
const podmanSeccompProfile = "/run/arc-podman/seccomp.json"

// podmanSeccompScript writes podman's default profile with io_pgetevents and io_pgetevents_time64
// allowed, and nothing else changed. podman 6.1.3's profile (containers-common) refuses both with
// EPERM, where Docker's default profile allows them. Debian 13's libaio (libaio1t64 0.3.113-8) makes
// io_getevents with no timeout the io_pgetevents syscall, so libaio users in a job's container
// failed: bcachefs-tools' `bcachefs format` died with "io_getevents() error: Operation not
// permitted" (rust-fs-bcachefs run 46193715463 and #745). The calls only wait on an AIO context the
// process made with io_setup, which the profile already allows.
//
// podman refuses to start any container when the named profile is missing, so if the change fails
// for any reason the sidecar copies the default profile unchanged instead (podmanSeccompStep).
const podmanSeccompScript = `#!/usr/bin/env python3
import json
import os
import sys

ALLOW = ["io_pgetevents", "io_pgetevents_time64"]

src, dst = sys.argv[1], sys.argv[2]
with open(src) as f:
    profile = json.load(f)
rules = []
for rule in profile["syscalls"]:
    if rule.get("action") != "SCMP_ACT_ALLOW":
        rule["names"] = [n for n in rule["names"] if n not in ALLOW]
        if not rule["names"]:
            continue
    rules.append(rule)
rules.append({"names": ALLOW, "action": "SCMP_ACT_ALLOW"})
profile["syscalls"] = rules
os.makedirs(os.path.dirname(dst), exist_ok=True)
with open(dst + ".tmp", "w") as f:
    json.dump(profile, f, indent=1)
os.rename(dst + ".tmp", dst)
`

// podmanSeccompStep is the sidecar's shell step that writes podmanSeccompProfile, ahead of podman.
// When the script fails, the default profile goes there unchanged, because podman starts no
// container at all when the profile containers.conf names is missing.
func podmanSeccompStep() string {
	return podmanConfigDir + "/seccomp-allow-pgetevents " + podmanDefaultSeccomp + " " + podmanSeccompProfile +
		" || { echo 'seccomp-allow-pgetevents failed: containers get the default profile, without io_pgetevents' >&2; " +
		"mkdir -p " + path.Dir(podmanSeccompProfile) + " && cp " + podmanDefaultSeccomp + " " + podmanSeccompProfile + "; }; "
}

// rejectForksHook refuses every job started by a pull request from a fork, before its first step.
// The runner runs it, so nothing in the pull request can skip it; a non-zero exit fails the job.
//
// Node rather than jq, because node ships inside the runner. The runner carries several builds and
// the newest by name is node24_alpine, linked against musl, which cannot run on the glibc image: the
// first build that runs is used (homelab-server #158).
const rejectForksHook = `#!/bin/bash
set -euo pipefail
node=
for candidate in $(ls -d /home/runner/externals/node*/bin/node 2>/dev/null | sort -rV); do
  if "$candidate" -e 0 2>/dev/null; then node=$candidate; break; fi
done
if [ -z "$node" ]; then echo '::error::reject-forks: no node in the runner that runs here' >&2; exit 1; fi
exec "$node" - "$GITHUB_EVENT_PATH" "$GITHUB_EVENT_NAME" <<'JS'
const [path, name] = process.argv.slice(2);
const event = JSON.parse(require('fs').readFileSync(path, 'utf8'));
const base = event.repository && event.repository.full_name;
let head = null;
if (name.startsWith('pull_request')) {
  head = event.pull_request && event.pull_request.head && event.pull_request.head.repo
    ? event.pull_request.head.repo.full_name : 'a deleted fork';
} else if (name === 'workflow_run') {
  head = event.workflow_run && event.workflow_run.head_repository
    ? event.workflow_run.head_repository.full_name : null;
}
if (head !== null && head !== base) {
  console.error('::error::This runner refuses jobs from forks (' + head + ' -> ' + base + ', event ' + name + ').');
  process.exit(1);
}
JS
`

// hookSteps are the job-started hook's parts a pool has.
type hookSteps struct {
	rejectForks, claim, custom bool
	// The namespaces of the Controller's crates mirror and actions cache, "" when the pool does not
	// use them.
	cratesMirror, actionsCache string
	// clusterDomain is the pool's cluster domain, which names the caches' Services fully.
	clusterDomain string
}

// jobStartedScript is the hook the runner calls: the fork check first, when the pool asks for it,
// then the runner-gate claim, then the caches, then the pool's own script. The fork check, the claim
// and the pool's script failing fails the job; the caches never do.
func jobStartedScript(s hookSteps) string {
	var b strings.Builder
	b.WriteString("#!/bin/bash\nset -euo pipefail\n")
	if s.rejectForks {
		b.WriteString(hooksDir + "/reject-forks.sh\n")
	}
	// After the fork check, so a refused job claims nothing.
	if s.claim {
		b.WriteString(hooksDir + "/" + gateClaimFile + "\n")
	}
	// Each cache step falls back to GitHub's service on its own; || true is for a broken one.
	if s.cratesMirror != "" {
		b.WriteString(hooksDir + "/" + cratesMirrorHookFile + " || true\n")
	}
	if s.actionsCache != "" {
		b.WriteString(hooksDir + "/" + actionsCacheHookFile + " || true\n")
	}
	if s.custom {
		b.WriteString(hooksDir + "/custom.sh\n")
	}
	return b.String()
}

// hookFiles is the ConfigMap the hook directory is mounted from. claim adds the runner-gate claim.
func hookFiles(h PoolHook, claim bool) (map[string]string, error) {
	return poolHookFiles(h, hookSteps{claim: claim})
}

// reserved reports whether the plugin writes a hook file of this name itself, for these steps.
func (s hookSteps) reserved(name string) bool {
	switch name {
	case jobStartedHook, "reject-forks.sh", "custom.sh":
		return true
	case gateClaimFile:
		return s.claim
	case cratesMirrorHookFile:
		return s.cratesMirror != ""
	case actionsCacheHookFile:
		return s.actionsCache != ""
	}
	return false
}

// poolHookFiles is the hook directory for the given steps; rejectForks and custom come from h.
func poolHookFiles(h PoolHook, s hookSteps) (map[string]string, error) {
	files := map[string]string{}
	for name, content := range h.Files {
		if s.reserved(name) || !regexp.MustCompile(`^[A-Za-z0-9._-]+$`).MatchString(name) {
			return nil, fmt.Errorf("hook file %q: a reserved or invalid name", name)
		}
		files[name] = content
	}
	s.rejectForks = h.RejectForks == nil || *h.RejectForks
	s.custom = h.Script != nil && *h.Script != ""
	if s.rejectForks {
		files["reject-forks.sh"] = rejectForksHook
	}
	if s.claim {
		files[gateClaimFile] = gateClaimHook
	}
	if s.cratesMirror != "" {
		files[cratesMirrorHookFile] = cratesMirrorHook(s.cratesMirror, s.domain())
	}
	if s.actionsCache != "" {
		files[actionsCacheHookFile] = actionsCacheHook(s.actionsCache, s.domain())
	}
	if s.custom {
		files["custom.sh"] = *h.Script
	}
	files[jobStartedHook] = jobStartedScript(s)
	return files, nil
}

func (s hookSteps) domain() string { return orDefault(&s.clusterDomain, defaultClusterDomain) }

// poolHookSteps are the hook steps a pool's inputs ask for, but for rejectForks and custom, which
// poolHookFiles reads from the hook.
func poolHookSteps(a PoolArgs) hookSteps {
	s := hookSteps{claim: a.GateClaim != nil, clusterDomain: clusterDomainOf(a.ClusterDomain)}
	if a.CratesMirror != nil {
		s.cratesMirror = poolCratesMirrorNamespace(*a.CratesMirror)
	}
	if a.ActionsCache != nil {
		s.actionsCache = poolActionsCacheNamespace(*a.ActionsCache)
	}
	return s
}

func podmanFiles(mirror *PoolRegistryMirror, clusterDomain string) map[string]string {
	files := map[string]string{"storage.conf": podmanStorageConf, "containers.conf": podmanContainersConf, "crun": crunWrapper, "strip-default-acls": stripDefaultACLsScript, "seccomp-allow-pgetevents": podmanSeccompScript}
	if mirror != nil {
		// checkPool has refused a pool whose upstreams are not registry hosts.
		if conf, err := registryMirrorConf(*mirror, clusterDomain); err == nil {
			files[registryMirrorFile] = conf
		}
	}
	return files
}

// podmanCapabilities are namespaced to the pod: mounts and bridges for nested containers.
// SYS_PTRACE: docker exec and health checks open a container process's namespaces.
var podmanCapabilities = []string{"SYS_ADMIN", "NET_ADMIN", "SYS_PTRACE"}

// podmanServiceCommand serves podman's Docker-compatible API on <socketDir>/docker.sock. catatonit
// reaps the DNS server and other daemons podman leaves behind. podman schedules health checks with
// systemd timers, and there is no systemd here, so without the loop a services: container stays
// "starting" and the job never starts.
func podmanServiceCommand(socketDir string) []string {
	socket := socketDir + "/docker.sock"
	// The seccomp profile containers.conf names is written first (podmanSeccompStep): without it podman
	// starts no container at all.
	return []string{"/usr/libexec/podman/catatonit", "--", "sh", "-c",
		podmanSeccompStep() +
			"(until [ -S " + socket + " ]; do sleep 0.2; done; chmod 666 " + socket + ") & " +
			"(while sleep 2; do for c in $(podman ps -q --filter health=starting --filter health=unhealthy --filter health=healthy); do podman healthcheck run \"$c\" >/dev/null 2>&1; done; done) & " +
			"exec podman system service --time=0 unix://" + socket}
}

// podmanEnv points podman at the mounted configuration (podmanFiles), as name and value pairs in a
// fixed order: reordering them would roll every pool's runners.
func podmanEnv() [][2]string {
	return [][2]string{
		{"CONTAINERS_STORAGE_CONF", podmanConfigDir + "/storage.conf"},
		{"CONTAINERS_CONF_OVERRIDE", podmanConfigDir + "/containers.conf"},
	}
}

func podmanEnvList() []any {
	var out []any
	for _, e := range podmanEnv() {
		out = append(out, map[string]any{"name": e[0], "value": e[1]})
	}
	return out
}

func toAny(values []string) []any {
	out := make([]any, len(values))
	for i, v := range values {
		out[i] = v
	}
	return out
}

func orDefault(v *string, d string) string {
	if v == nil || *v == "" {
		return d
	}
	return *v
}

// envList turns a map into the container env list, in name order so the result is stable.
func envList(m map[string]string) []any {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]any, 0, len(names))
	for _, k := range names {
		out = append(out, map[string]any{"name": k, "value": m[k]})
	}
	return out
}

// podTemplate is the runner pod: the runner and its podman sidecar.
func podTemplate(a PoolArgs) map[string]any {
	if a.VM != nil {
		return vmPodTemplate(a)
	}
	// No CPU or memory limit unless the pool sets one: the owner's decision (2026-11-27) is that
	// runners use whatever the machine has free, and a job that loses out fails and is rerun, rather
	// than every job being held to a fixed share. Small requests place the pod and weight it under
	// contention. The disk limits stay, because a job filling the node's disk takes the whole node
	// down with it, not just itself.
	runnerLimits := map[string]any{
		"ephemeral-storage": orDefault(a.EphemeralStorageLimit, "10Gi"),
	}
	dockerLimits := map[string]any{
		"ephemeral-storage": orDefault(a.DockerStorageLimit, "20Gi"),
	}
	if a.CPULimit != nil && *a.CPULimit != "" {
		runnerLimits["cpu"] = *a.CPULimit
	}
	if a.MemoryLimit != nil && *a.MemoryLimit != "" {
		runnerLimits["memory"] = *a.MemoryLimit
	}
	if a.DockerMemoryLimit != nil && *a.DockerMemoryLimit != "" {
		dockerLimits["memory"] = *a.DockerMemoryLimit
	}
	devices := make([]string, 0, len(a.Devices))
	for res := range a.Devices {
		devices = append(devices, res)
	}
	sort.Strings(devices)
	// Both containers get each device: jobs use it directly in the runner, and through containers
	// the podman sidecar runs (`docker run --device /dev/kvm`). So a pod takes the count twice, which
	// the device plugin's count has to allow for.
	for _, res := range devices {
		runnerLimits[res] = a.Devices[res]
		dockerLimits[res] = a.Devices[res]
	}

	env := map[string]string{
		"ACTIONS_RUNNER_HOOK_JOB_STARTED": hooksDir + "/" + jobStartedHook,
		"DOCKER_HOST":                     "unix://" + dockerSocketDir + "/docker.sock",
		// podman serves the classic build API; BuildKit needs cgroups.
		"DOCKER_BUILDKIT": "0",
	}
	// gateClaim owns the claim script's URL, so a leftover hook.env value cannot point it elsewhere.
	if a.GateClaim != nil {
		env[gateClaimEnv] = gateClaimURL(*a.GateClaim)
	}
	// The patched runner no longer sets ACTIONS_RESULTS_URL, so the pod sets GitHub's own, which the
	// job-started hook replaces with the cache server's for a job when the server answers.
	if a.ActionsCache != nil {
		env["ACTIONS_RESULTS_URL"] = githubResultsURL
	}
	// The pool's job defaults first, then the hook's own variables, then the runner's, which a pool
	// must not override (the hook path, Docker's socket, the claim URL).
	merged := map[string]string{}
	for k, v := range knownStringMap(a.Env) {
		merged[k] = v
	}
	if a.Hook != nil {
		for k, v := range knownStringMap(a.Hook.Env) {
			merged[k] = v
		}
	}
	for k, v := range env {
		merged[k] = v
	}
	env = merged

	runnerRequests := map[string]any{
		"cpu":               orDefault(a.CPURequest, "100m"),
		"memory":            orDefault(a.MemoryRequest, "256Mi"),
		"ephemeral-storage": orDefault(a.EphemeralStorageRequest, "2Gi"),
	}
	// One slot, on the runner container only, so a pod counts once. An extended resource cannot be
	// overcommitted, so its request and limit must be the same.
	if slot := slotResource(a); slot != "" {
		runnerRequests[slot] = "1"
		runnerLimits[slot] = "1"
	}

	// The actions cache's runner patch, before the runner starts (actionscache.go).
	runnerPatch := ""
	if a.ActionsCache != nil {
		runnerPatch = runnerPatchCommand()
	}

	// Tool layers are linked into the runner's home before it starts (toolLayerLinkScript).
	if len(a.ToolLayers) > 0 {
		runnerPatch += toolLayerLinkScript
	}

	runner := map[string]any{
		"name":  "runner",
		"image": orDefault(a.Image, DefaultRunnerImage),
		// When pods scale from zero, the homelab's first Docker step ran about a second
		// before podman created the socket ("dial unix /run/docker/docker.sock: no such file
		// or directory"). The image's run.sh ignores RUNNER_WAIT_FOR_DOCKER_IN_SECONDS.
		// Wait for the socket here as in homelab-server PR #161.
		"command": []any{"sh", "-c", runnerPatch + "for i in $(seq 1 120); do [ -S " + dockerSocketDir + "/docker.sock ] && break; sleep 0.5; done; exec /home/runner/run.sh"},
		"env":     envList(env),
		// Memory too: reserve little, cap at the limit. When a node runs out, the kernel and kubelet
		// kill whatever is furthest over its request, so a CI job dies before the cluster's services.
		"resources": map[string]any{
			"requests": runnerRequests,
			"limits":   runnerLimits,
		},
		"securityContext": map[string]any{
			"allowPrivilegeEscalation": true, // sudo; contained by hostUsers: false
			"seccompProfile":           map[string]any{"type": "RuntimeDefault"},
			// FUSE mounts: root in the pod's user namespace only, as the sidecar is.
			"capabilities":    map[string]any{"add": []any{"SYS_ADMIN"}},
			"appArmorProfile": map[string]any{"type": "Unconfined"},
		},
		"volumeMounts": []any{
			map[string]any{"name": "work", "mountPath": "/home/runner/_work"},
			// Shared /tmp: `docker run -v /tmp/x:/x` resolves the path in the sidecar.
			map[string]any{"name": "tmp", "mountPath": "/tmp"},
			map[string]any{"name": "hooks", "mountPath": hooksDir, "readOnly": true},
			map[string]any{"name": "docker-socket", "mountPath": dockerSocketDir},
		},
	}

	docker := map[string]any{
		"name":  "docker",
		"image": orDefault(a.PodmanImage, DefaultPodmanImage),
		// catatonit reaps the DNS server and other daemons podman leaves behind. podman schedules
		// health checks with systemd timers, and there is no systemd here, so without the loop a
		// services: container stays "starting" and the job never starts. Before podman: its storage
		// and the volumes jobs bind-mount lose any inherited default ACL (stripDefaultACLsScript), and
		// the containers' seccomp profile is written (podmanSeccompScript).
		"command": []any{"/usr/libexec/podman/catatonit", "--", "sh", "-c",
			podmanConfigDir + "/strip-default-acls /var/lib/containers /home/runner/_work /tmp" +
				" || echo 'strip-default-acls failed: files in containers may ignore their umask' >&2; " +
				podmanSeccompStep() +
				"(until [ -S " + dockerSocketDir + "/docker.sock ]; do sleep 0.2; done; chmod 666 " + dockerSocketDir + "/docker.sock) & " +
				"(while sleep 2; do for c in $(podman ps -q --filter health=starting --filter health=unhealthy --filter health=healthy); do podman healthcheck run \"$c\" >/dev/null 2>&1; done; done) & " +
				"exec podman system service --time=0 unix://" + dockerSocketDir + "/docker.sock"},
		"env": []any{
			map[string]any{"name": "CONTAINERS_STORAGE_CONF", "value": podmanConfigDir + "/storage.conf"},
			map[string]any{"name": "CONTAINERS_CONF_OVERRIDE", "value": podmanConfigDir + "/containers.conf"},
		},
		"resources": map[string]any{
			"requests": map[string]any{"cpu": "100m", "memory": orDefault(a.DockerMemoryRequest, "128Mi"), "ephemeral-storage": "1Gi"},
			"limits":   dockerLimits,
		},
		"securityContext": map[string]any{
			// Root of the pod's user namespace: an unprivileged UID on the node.
			"runAsUser":                0,
			"privileged":               false,
			"allowPrivilegeEscalation": true,
			"capabilities":             map[string]any{"add": toAny(podmanCapabilities)},
			"procMount":                "Unmasked",
			"seccompProfile":           map[string]any{"type": "Unconfined"},
			"appArmorProfile":          map[string]any{"type": "Unconfined"},
		},
		"volumeMounts": []any{
			// Same path as the runner, so `docker run -v $PWD:/src` finds the checkout.
			map[string]any{"name": "work", "mountPath": "/home/runner/_work"},
			map[string]any{"name": "tmp", "mountPath": "/tmp"},
			map[string]any{"name": "docker-socket", "mountPath": dockerSocketDir},
			map[string]any{"name": "podman-config", "mountPath": podmanConfigDir, "readOnly": true},
		},
	}
	if a.RegistryMirror != nil {
		// A drop-in beside the image's own registries.conf, which keeps its search list and aliases.
		docker["volumeMounts"] = append(docker["volumeMounts"].([]any),
			map[string]any{"name": "podman-config", "mountPath": registryMirrorDropIn, "subPath": registryMirrorFile, "readOnly": true})
	}

	spec := map[string]any{
		"automountServiceAccountToken": false,
		// Root in the pod (sudo, apt-get) is an unprivileged UID on the node.
		"hostUsers": false,
		// Look a dotted name up as given first, as GitHub's runners do. With Kubernetes' ndots:5 the
		// namespace's search suffix came first, and a test of which name was queried failed.
		"dnsConfig":  map[string]any{"options": []any{map[string]any{"name": "ndots", "value": "1"}}},
		"containers": []any{runner, docker},
		"volumes": []any{
			// Node-local, never network storage.
			map[string]any{"name": "work", "emptyDir": map[string]any{"sizeLimit": orDefault(a.WorkVolumeSize, "10Gi")}},
			map[string]any{"name": "hooks", "configMap": map[string]any{"name": hooksConfigMap, "defaultMode": 0o555}},
			map[string]any{"name": "docker-socket", "emptyDir": map[string]any{}},
			map[string]any{"name": "tmp", "emptyDir": map[string]any{}},
			map[string]any{"name": "podman-config", "configMap": map[string]any{"name": podmanConfigMap, "defaultMode": 0o555}},
		},
	}
	// Spread a pool's runners evenly across nodes, HARD: soft spreading put four on one 4-core node
	// and a `go test -race` suite timed out. On a one-node cluster it does nothing, so it is optional.
	if a.TopologySpread != nil && *a.TopologySpread {
		spec["topologySpreadConstraints"] = []any{map[string]any{
			"maxSkew":           1,
			"topologyKey":       "kubernetes.io/hostname",
			"whenUnsatisfiable": "DoNotSchedule",
			"labelSelector":     map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/component": "runner"}},
		}}
	}
	if len(a.NodeSelector) > 0 {
		spec["nodeSelector"] = a.NodeSelector
	}
	// One budget the runner and the sidecar share (pod-level resources, Kubernetes 1.34+), instead of
	// a fixed split that leaves one container's share idle while the other is OOM-killed.
	if r := a.PodResources; r != nil {
		res := map[string]any{}
		if lim := quantities(r.CPULimit, r.MemoryLimit); len(lim) > 0 {
			res["limits"] = lim
			// Both containers share these limits. Kubernetes rejects container limits above
			// the pod limit, including our default memory limits when the pod budget is smaller.
			for resource := range lim {
				delete(runnerLimits, resource)
				delete(dockerLimits, resource)
			}
		}
		if req := quantities(r.CPURequest, r.MemoryRequest); len(req) > 0 {
			res["requests"] = req
		}
		if len(res) > 0 {
			spec["resources"] = res
		}
	}
	if a.PriorityClassName != nil && *a.PriorityClassName != "" {
		spec["priorityClassName"] = *a.PriorityClassName
	}
	for _, name := range slices.Sorted(maps.Keys(a.ToolLayers)) {
		volume := toolLayerVolume(name)
		spec["volumes"] = append(spec["volumes"].([]any), map[string]any{"name": volume,
			"image": map[string]any{"reference": a.ToolLayers[name], "pullPolicy": "IfNotPresent"}})
		// The sidecar too, at the same path, so `docker run -v /opt/tool-layers/x:/x` finds it.
		for _, c := range []map[string]any{runner, docker} {
			c["volumeMounts"] = append(c["volumeMounts"].([]any),
				map[string]any{"name": volume, "mountPath": toolLayersDir + "/" + name, "readOnly": true})
		}
	}
	if len(a.SupplementalGroups) > 0 {
		groups := make([]any, len(a.SupplementalGroups))
		for i, g := range a.SupplementalGroups {
			groups[i] = g
		}
		spec["securityContext"] = map[string]any{"supplementalGroups": groups}
	}
	t := map[string]any{"spec": spec}
	// ARC copies the template's annotations onto each runner pod, and containerd and its NRI plugins
	// read them from the pod sandbox.
	annotations := map[string]any{}
	// The pod-wide annotation, so the class reaches every container: the runner, and the podman
	// sidecar, where docker builds and job services do their IO.
	if class := orDefault(a.BlockioClass, ""); class != "" {
		annotations[blockioPodAnnotation] = class
	}
	for k, v := range swapAnnotations(a) {
		annotations[k] = v
	}
	if len(annotations) > 0 {
		t["metadata"] = map[string]any{"annotations": annotations}
	}
	return t
}

// toolLayersDir is where a pool's tool layers are mounted, one directory per layer.
const toolLayersDir = "/opt/tool-layers"

// toolLayerLinkScript links what the tool layers hold into the places the usual setup steps look, so
// those steps find it installed and write nothing:
//   - rustup/toolchains/<toolchain> into ~/.rustup/toolchains, with its rustup/update-hashes file:
//     `rustup toolchain install` (dtolnay/rust-toolchain) then reports it unchanged. A layer holds a
//     pinned version with the components and targets the workflows add; never a channel such as
//     stable, which rustup would try to update in place. rustup cannot add to the read-only layer, so
//     ~/.cargo/bin/rustup is rustupShim: asked for a component or target a linked toolchain lacks, it
//     first replaces the link with a writable copy of that toolchain, and the job pays the install it
//     paid before the layers instead of failing.
//   - cargo/bin/<name> into ~/.cargo/bin, on PATH: rustup, its proxies (cargo, rustc, …) and cargo
//     tools. The first layer to have a name wins.
//   - toolcache/<tool>/<version> into the runner's tool cache, with its <arch>.complete marker: the
//     actions/setup-* actions then use it.
const toolLayerLinkScript = `for l in ` + toolLayersDir + `/*/; do ` +
	`for t in "$l"rustup/toolchains/*; do [ -e "$t" ] || continue; mkdir -p "$HOME/.rustup/toolchains" "$HOME/.rustup/update-hashes"; ` +
	`ln -sfn "$t" "$HOME/.rustup/toolchains/"; h="$l"rustup/update-hashes/"${t##*/}"; if [ -f "$h" ]; then cp "$h" "$HOME/.rustup/update-hashes/"; fi; done; ` +
	`for b in "$l"cargo/bin/*; do [ -e "$b" ] || continue; mkdir -p "$HOME/.cargo/bin"; [ -e "$HOME/.cargo/bin/${b##*/}" ] || ln -s "$b" "$HOME/.cargo/bin/"; done; ` +
	`for v in "$l"toolcache/*/*; do [ -d "$v" ] || continue; d="${RUNNER_TOOL_CACHE:-/home/runner/_work/_tool}/$(basename "$(dirname "$v")")"; mkdir -p "$d"; ln -sfn "$v" "$d/"; done; ` +
	`done; r="$HOME/.cargo/bin/rustup"; if [ -L "$r" ]; then real=$(readlink "$r"); rm "$r"; ` +
	`sed "s|@REAL@|$real|" > "$r" <<'SHIM'` + "\n" + rustupShim + "SHIM\n" + `chmod 755 "$r"; fi; ` +
	`export PATH="$HOME/.cargo/bin:$PATH"; `

// rustupShim stands in for rustup when the tool layers link toolchains (toolLayerLinkScript, which
// writes the real rustup's path for @REAL@). The items a command adds are the operands of `target add`
// and `component add` and the --target/--component values of any command, comma lists split. For
// each toolchain that is a link into a tool layer and lacks one of them (not in its
// lib/rustlib/components, as itself without -preview or as rust-std-<target>), the link is replaced
// with a copy of the toolchain before rustup runs.
const rustupShim = `#!/bin/sh
items= prev= sub= n=0
case "$1 $2" in "target add"|"component add") sub=1;; esac
for a in "$@"; do
  n=$((n+1))
  case "$prev" in --target|-t|--component|-c) items="$items $(echo "$a" | tr , ' ')";; esac
  case "$a" in --target=*|--component=*) items="$items $(echo "${a#*=}" | tr , ' ')";; esac
  if [ -n "$sub" ] && [ "$n" -gt 2 ] && [ "$prev" != --toolchain ]; then case "$a" in -*) ;; *) items="$items $a";; esac; fi
  prev=$a
done
for d in "$HOME"/.rustup/toolchains/*; do
  [ -n "$items" ] && [ -L "$d" ] || continue
  src=$(readlink -f "$d"); case "$src" in ` + toolLayersDir + `/*) ;; *) continue;; esac
  for i in $items; do
    grep -q -e "^${i%-preview}" -e "^rust-std-$i\$" "$src/lib/rustlib/components" 2>/dev/null && continue
    echo "rustup: $i is not in the tool layer's ${d##*/}; using a writable copy of it" >&2
    cp -a "$src" "$d.copy.$$" && rm "$d" && mv "$d.copy.$$" "$d"
    break
  done
done
exec @REAL@ "$@"
`

// toolLayerPattern is a tool layer's name: its directory, and with dots made dashes its volume's name.
var toolLayerPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,50}[a-z0-9])?$`)

// toolLayerVolume is the pod volume of a tool layer: a volume name takes no dots.
func toolLayerVolume(name string) string {
	return "tool-" + strings.ReplaceAll(name, ".", "-")
}

// checkToolLayers refuses a name that is no directory name or whose volume another layer's has, and an
// image not pinned by digest: a tag would let a node keep an old toolchain under the same name.
func checkToolLayers(layers map[string]string) error {
	volumes := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(layers)) {
		if !toolLayerPattern.MatchString(name) {
			return fmt.Errorf("toolLayers: %q must be lower-case letters, digits, '.' and '-', at most 52 characters", name)
		}
		if other, ok := volumes[toolLayerVolume(name)]; ok {
			return fmt.Errorf("toolLayers: %q and %q differ only in '.' and '-'", other, name)
		}
		volumes[toolLayerVolume(name)] = name
		if !strings.Contains(layers[name], "@sha256:") {
			return fmt.Errorf("toolLayers: %s's image %q must be pinned by digest (image@sha256:…)", name, layers[name])
		}
	}
	return nil
}

// blockioPodAnnotation sets the containerd blockio class of every container in a pod (goresctrl's
// BlockioPodAnnotation, which containerd's CRI plugin reads).
const blockioPodAnnotation = "blockio.resources.beta.kubernetes.io/pod"

// blockioClassPattern is a class name as a goresctrl blockio config names it: a YAML key, kept to
// characters that need no quoting there and are safe in an annotation value.
var blockioClassPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_.-]{0,61}[A-Za-z0-9])?$`)

// defaultSlotResource is the extended resource a node's runner slots are published as.
const defaultSlotResource = "runners.antimatter.studios/slot"

// slotResourcePattern is an extended resource name: a domain prefix outside kubernetes.io, a slash,
// and a name, as the API server accepts it.
var slotResourcePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)+/[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)

// slotResource is the resource each runner pod takes one of, or "" when the pool does not use slots.
func slotResource(a PoolArgs) string {
	if a.Slots == nil || a.Slots.Enabled == nil || !*a.Slots.Enabled {
		return ""
	}
	return orDefault(a.Slots.ResourceName, defaultSlotResource)
}

func quantities(cpu, memory *string) map[string]any {
	out := map[string]any{}
	if cpu != nil && *cpu != "" {
		out["cpu"] = *cpu
	}
	if memory != nil && *memory != "" {
		out["memory"] = *memory
	}
	return out
}

// maxRunnersAgentAnnotation marks an AutoscalingRunnerSet whose live maxRunners the runner-gate agent
// owns. Its value carries no number: there is no cap, the agent follows the machines' load.
const (
	maxRunnersAgentAnnotation = "runners.antimatter.studios/max-runners-agent"
	maxRunnersAgentValue      = "true"
)

func agentOwnsMaxRunners(a PoolArgs) bool {
	return a.MaxRunnersAgent != nil && a.MaxRunnersAgent.Enabled != nil && *a.MaxRunnersAgent.Enabled
}

// scaleSetValues are the gha-runner-scale-set chart's values for a pool.
func scaleSetValues(a PoolArgs, secretName string, runnerGroup string) map[string]any {
	v := map[string]any{
		"githubConfigUrl":    strings.TrimSuffix(a.ConfigURL, "/"),
		"githubConfigSecret": secretName,
		"runnerScaleSetName": a.ScaleSetName,
		"minRunners":         intOr(a.MinRunners, 0),
		"maxRunners":         intOr(a.MaxRunners, 2),
		"template":           podTemplate(a),
	}
	if agentOwnsMaxRunners(a) {
		// The agent writes the live value. This is where a new scale set starts; NewPool replaces
		// it with the live value once the scale set exists. maxRunners is never left out: ARC reads
		// a missing one as unlimited. The marker is an annotation the chart puts on the
		// AutoscalingRunnerSet alone, which is what the agent lists.
		v["maxRunners"] = agentStartMaxRunners(a)
		v["resourceMeta"] = map[string]any{"autoscalingRunnerSet": map[string]any{
			"annotations": map[string]any{maxRunnersAgentAnnotation: maxRunnersAgentValue},
		}}
	}
	if runnerGroup != "" {
		v["runnerGroup"] = runnerGroup
	}
	if t := listenerTemplate(a); t != nil {
		v["listenerTemplate"] = t
	}
	return v
}

// listenerTemplate is what the pool's listener pod adds to ARC's own, or nil to leave it alone.
func listenerTemplate(a PoolArgs) map[string]any {
	class := orDefault(a.ListenerPriorityClassName, "")
	scrape := a.ListenerScrapeAnnotations != nil && *a.ListenerScrapeAnnotations
	if class == "" && a.ListenerResources == nil && !scrape {
		return nil
	}
	// ARC merges this container into its own by name. The CRD requires the list, even with nothing
	// to add to the container.
	listener := map[string]any{"name": "listener"}
	if a.ListenerResources != nil {
		listener["resources"] = a.ListenerResources.values()
	}
	spec := map[string]any{
		"containers": []any{listener},
		// ARC copies this from the template even when unset, which would drop the listener's own 60 s
		// to Kubernetes' 30 s.
		"terminationGracePeriodSeconds": listenerGracePeriodSeconds,
	}
	if class != "" {
		spec["priorityClassName"] = class
	}
	t := map[string]any{"spec": spec}
	if scrape {
		t["metadata"] = map[string]any{"annotations": scrapeAnnotations()}
	}
	return t
}

func intOr(v *int, d int) int {
	if v == nil {
		return d
	}
	return *v
}

var (
	poolIDPattern    = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$`)
	configURLPattern = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)?$`)
	// <machine>-<os>-<arch>, e.g. ryzen-linux-x64, optionally with the role -merge: a pool for merge_group
	// jobs beside the shared one, which the runner-gate serves first (ryzen-linux-x64-merge).
	scaleSetPattern = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*-(?:linux|windows|macos)-(?:x64|arm64)(?:-merge)?$`)
)

// checkPool refuses a pool that cannot work, before anything is created.
func checkPool(a PoolArgs) error {
	if !poolIDPattern.MatchString(a.ID) {
		return fmt.Errorf("poolId %q must be a DNS-safe name of at most 40 characters", a.ID)
	}
	if !configURLPattern.MatchString(strings.TrimSuffix(a.ConfigURL, "/")) {
		return fmt.Errorf("pool %s: configUrl %q must be a GitHub organisation or repository URL", a.ID, a.ConfigURL)
	}
	if !scaleSetPattern.MatchString(a.ScaleSetName) {
		return fmt.Errorf("pool %s: scaleSetName %q must be <machine>-<os>-<arch>, e.g. ryzen-linux-x64, or that with -merge", a.ID, a.ScaleSetName)
	}
	if err := checkClusterDomain(a.ClusterDomain); err != nil {
		return fmt.Errorf("pool %s: %w", a.ID, err)
	}
	minR, maxR := intOr(a.MinRunners, 0), intOr(a.MaxRunners, 2)
	if agentOwnsMaxRunners(a) {
		maxR = agentStartMaxRunners(a)
	}
	if minR < 0 {
		return fmt.Errorf("pool %s: minRunners must not be negative", a.ID)
	}
	if maxR < 1 || maxR < minR {
		return fmt.Errorf("pool %s: maxRunners must be at least 1 and at least minRunners", a.ID)
	}
	if (a.app() == nil) == (a.Token == nil) {
		return fmt.Errorf("pool %s: give exactly one of app (a GitHub App, recommended) or token (a PAT)", a.ID)
	}
	if a.RunnerGroup != nil && orgOf(a.ConfigURL) == "" {
		return fmt.Errorf("pool %s: a runner group needs an organisation configUrl", a.ID)
	}
	if a.GateClaim != nil {
		if err := checkGateClaim(*a.GateClaim); err != nil {
			return fmt.Errorf("pool %s: %w", a.ID, err)
		}
	}
	hook := PoolHook{}
	if a.Hook != nil {
		hook = *a.Hook
	}
	if _, err := poolHookFiles(hook, poolHookSteps(a)); err != nil {
		return fmt.Errorf("pool %s: %w", a.ID, err)
	}
	if a.CratesMirror != nil {
		if err := checkPoolCratesMirror(*a.CratesMirror); err != nil {
			return fmt.Errorf("pool %s: %w", a.ID, err)
		}
	}
	if a.ActionsCache != nil {
		if err := checkPoolActionsCache(*a.ActionsCache); err != nil {
			return fmt.Errorf("pool %s: %w", a.ID, err)
		}
	}
	if a.RegistryMirror != nil {
		if _, err := registryMirrorConf(*a.RegistryMirror, clusterDomainOf(a.ClusterDomain)); err != nil {
			return fmt.Errorf("pool %s: %w", a.ID, err)
		}
	}
	if a.BlockioClass != nil && !blockioClassPattern.MatchString(*a.BlockioClass) {
		return fmt.Errorf("pool %s: blockioClass %q must be a class name of letters, digits, '-', '_' and '.', at most 63 characters; leave it out for none", a.ID, *a.BlockioClass)
	}
	if err := checkToolLayers(a.ToolLayers); err != nil {
		return fmt.Errorf("pool %s: %w", a.ID, err)
	}
	if a.SwapPerContainer != nil {
		if _, err := checkSwapPerContainer(*a.SwapPerContainer); err != nil {
			return fmt.Errorf("pool %s: %w; leave it out for the kubelet's swap", a.ID, err)
		}
	}
	if a.ListenerResources != nil && len(a.ListenerResources.values()) == 0 {
		return fmt.Errorf("pool %s: listenerResources sets no request or limit; leave it out for none", a.ID)
	}
	if a.VM != nil {
		if err := checkPoolVM(a); err != nil {
			return fmt.Errorf("pool %s: %w", a.ID, err)
		}
	}
	if slot := slotResource(a); slot != "" {
		// kubernetes.io names are the cluster's own resources (cpu, memory); a slot there would
		// collide with them, or be rejected.
		if !slotResourcePattern.MatchString(slot) || strings.Contains(strings.SplitN(slot, "/", 2)[0], "kubernetes.io") {
			return fmt.Errorf("pool %s: slots.resourceName %q must be an extended resource name such as %s", a.ID, slot, defaultSlotResource)
		}
		if _, ok := a.Devices[slot]; ok {
			return fmt.Errorf("pool %s: slots.resourceName %q is also one of the pool's devices", a.ID, slot)
		}
	}
	return nil
}

// orgOf is the organisation of an organisation URL, or "" for a repository URL.
func orgOf(configURL string) string {
	parts := strings.Split(strings.TrimPrefix(strings.TrimSuffix(configURL, "/"), "https://github.com/"), "/")
	if len(parts) != 1 {
		return ""
	}
	return parts[0]
}
