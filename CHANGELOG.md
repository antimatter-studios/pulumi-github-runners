# Changelog

## Unreleased

- `GateAgent` with `manageMaxRunners` in apply mode may also create and delete AutoscalingRunnerSets in the
  runner namespaces: the `<pool>-now` scale sets runner-gate asks for when the owner starts a queued job at
  once (Start now). The agent deletes only the sets it labelled `runner-gate.antimatter-studios.com/now`.

- `GithubRunnerPool.toolLayers`: `~/.cargo/bin/rustup` is now a small wrapper. Asked for a target or component a
  linked toolchain lacks (`rustup target add`, `rustup component add`, `--target`/`--component` of any command),
  it first replaces the link with a writable copy of that toolchain, so the job pays the install it paid before
  the layers instead of failing on the read-only layer ("Read-only file system", rust-fs-ntfs
  `cross-build aarch64-apple-darwin`, 2026-12-04).

- New `GithubRunnerPool.toolLayers`: images mounted read-only into the runner and its podman sidecar at
  `/opt/tool-layers/<name>` (Kubernetes image volumes, on by default from 1.35), e.g. `{"rust-1.95.0":
  "ghcr.io/antimatter-studios/tool-layer-rust:…@sha256:…"}`. Before the runner starts, it links what each layer
  holds into the job's home: `rustup/toolchains/*` into `~/.rustup/toolchains` (with the update hash), `cargo/bin/*`
  into `~/.cargo/bin`, which goes on `PATH`, and `toolcache/<tool>/<version>` into the runner's tool cache. A
  pinned `rustup toolchain install` (dtolnay/rust-toolchain, rust-toolchain.toml) then finds the toolchain
  installed and writes nothing, where it unpacked about 1 GB per job before. Images must be pinned by digest. Off
  unless set.

- New `GiteaRunnerPool.networkPolicy`: an egress NetworkPolicy, `runners-egress`, in the pool's namespace that keeps
  runner pods (and the containers jobs start in their podman sidecar) to cluster DNS and the internet, with the
  private, carrier-grade NAT and link-local ranges refused unless `blockPrivate` is false, plus `allow` exceptions
  shaped like `GithubRunnerPool.networkPolicy.allow`. Nothing is admitted in. The StatefulSet depends on the policy,
  so no runner starts without it. There is no gate rule, since Gitea jobs claim nothing from the runner-gate. Off
  unless set.

- **Changed: a `vm` pool is no longer Guaranteed and can scale with the gate.** Its pod requests a small share, like
  the Linux runners: new `vm.memoryRequest` (default `512Mi`) and `vm.cpuRequest` (default `250m`). Its memory limit
  is the guest's `vm.memoryMiB` plus 1024 MiB, so the guest can use all of it without being killed, and there is
  no CPU limit. The scheduler counts what a guest reserves rather than its whole size, and the launcher's balloon
  (fs-windows-test-harness's vm-runner) gives back what the guest does not use. `maxRunnersAgent` is now allowed
  on a vm pool, so the runner-gate agent can scale it with the node's load. A `vm.memoryRequest` above the limit,
  or a request that is not a positive Kubernetes quantity, is refused.

- New `GithubRunnerPool.vm`: each job runs in a throwaway copy of a QEMU guest instead of the runner
  container, so a Linux node can run Windows jobs. The pod becomes a launcher
  (fs-windows-test-harness's `vm-runner` image, pinned by digest) with one container named `runner`
  and no podman sidecar. It mounts the node's published base (`vm.basePath`, written by `local-vm.py
  publish-base`) read-only and passes ARC's just-in-time configuration to the guest. It also passes
  the pool's job-started hooks, rewritten for Git for Windows' bash under `C:\fswth-hooks`, so the
  fork check and the gate claim run in the guest. The pool's `env`, `hook.env` and claim URL reach
  every job in the guest too. Requests equal limits: `vm.cpus` (default 4) and `vm.memoryMiB` (default
  6144) plus 1024 MiB for QEMU, so the pod is Guaranteed. The guest's overlay disk lives in the work
  volume (default 40Gi). A vm pool refuses the settings that only apply to the runner container or
  its sidecar, the Linux-only cache hooks, and `maxRunnersAgent`, since a vm pool has a fixed size.

- **Breaking: the package is renamed `pipeline-runners`** (#67). It holds both kinds of CI runner, GitHub's and
  Gitea's. Every token moves from `github-runners:index:<Type>` to `pipeline-runners:index:<Type>`, and the GitHub
  resources get clear names: `Pool` is now `GithubRunnerPool` and `Controller` is now `GithubRunnerController`
  (`GateAgent` and `ForkPrApproval` keep theirs). Also renamed: the plugin binary (`pulumi-resource-pipeline-runners`),
  the Go module (`github.com/antimatter-studios/pulumi-pipeline-runners/sdk/go`, package `pipelinerunners`), the npm
  package (`@antimatter-studios/pipeline-runners`) and the repository. Labels and annotations on cluster objects
  (`github-runners.antimatter.studios/*`) do not change. To move a stack without replacing anything, give each
  top-level resource an alias to its old type, e.g. `pulumi.Aliases([]pulumi.Alias{{Type:
  pulumi.String("github-runners:index:Pool")}})`; its children follow their parent's alias. Remove the aliases
  after one deploy.

- `GiteaRunnerPool`: Gitea Actions runners for one repository, organisation, user or instance, as a
  fixed-size StatefulSet with a persistent registration per runner, `docker://` labels (a podman
  volume per runner) or `:host` labels (your own image), rootless podman or privileged dind, a hard
  spread across hosts, no resource limits and no API token by default.

- **Fixed:** with `Pool.maxRunnersAgent`, a deploy no longer changes the scale set's live
  `maxRunners`. The Helm release ignored changes to `values.maxRunners`, so Pulumi kept the value from
  its state, and a deploy that changed anything else in the pool's release sent that stale value (16
  or 12 on the Ryzen) over the agent's live one (e.g. 7) until the agent set it again. Each deploy now
  reads the AutoscalingRunnerSet's live `spec.maxRunners` through the pool's kubernetes provider and
  renders that value; a new scale set starts at `maxRunners`, now 1 by default with the agent. A failed
  read stops the deploy. `maxRunners` is still always in the values, since ARC reads a missing one as
  unlimited. Pools without `maxRunnersAgent` are unchanged.

- New `Pool.swapPerContainer` and `Controller.swapPlugin`: a fixed amount of swap for every container
  of a pool's runner pods, e.g. `1Gi`, in place of LimitedSwap's share of its memory request (about
  305Mi for a 128Mi request on a node with 30.2Gi of RAM and 72Gi of swap). The pool sets the pod
  annotation `runners.antimatter.studios/swap-per-container` to the size in bytes. The Controller's
  `swapPlugin`, `{image}` pinned by digest, runs `nri-runner-swap` as a DaemonSet in its namespace:
  a containerd NRI plugin that connects to `/var/run/nri/nri.sock`, so it needs no containerd
  restart, and sets the unified cgroup resource `memory.swap.max` of each annotated container on
  create, on update (an in-place resize) and, for containers that already run, when it connects.
  Containers of other pods keep the kubelet's swap, and a node without the plugin starts containers
  with the kubelet's swap. The image is built and pushed to
  `ghcr.io/antimatter-studios/nri-runner-swap` by the new `nri-runner-swap-image` workflow. Off
  unless set: a pool without `swapPerContainer` renders the same template as before.

- The podman sidecar's containers may call `io_pgetevents` and `io_pgetevents_time64`. podman
  6.1.3's default seccomp profile refuses both with EPERM, where Docker's default profile allows
  them, and Debian 13's libaio (libaio1t64 0.3.113-8) makes `io_getevents` with no timeout the
  `io_pgetevents` syscall. So libaio users in a job's container failed: `bcachefs format` in
  rust-fs-bcachefs's kernel-oracle build died with `io_getevents() error: Operation not permitted`
  (run 46193715463, attempt 2; issue #745). Before podman starts, the sidecar writes the image's
  own `/usr/share/containers/seccomp.json` to `/run/arc-podman/seccomp.json` with those two calls
  allowed and every other rule as it was, and `containers.conf` names it as `seccomp_profile`. If the
  script fails, the default profile is copied there unchanged, because podman starts no container
  when the named profile is missing. Tested on the Ryzen (k3s v1.36.3, podman 6.1.3, kernel
  6.12.118): in a scratch runner pod, `docker run debian:trixie` with `bcachefs format` exited 1
  with that error before the change and 0 after it, and `io_uring_setup` stays refused (ENOSYS).

- A pool's NetworkPolicy now always lets its runners reach the Controller's registry mirror, crates
  mirror and actions cache, each on its own pods and ports, whether or not the pool sets
  `registryMirror`, `cratesMirror` or `actionsCache`. The rules use the namespace the pool names, or
  `arc-systems`. A job picks the caches when it starts, and before this, turning a cache off for a
  pool removed its egress rule at once: when the crates mirror was turned off, a job already running
  with it failed with `Could not connect to server` (captainsalvage #426). Turning a cache off now
  stops new jobs from using it, and lets running jobs finish. A pool without a `networkPolicy` is
  unaffected.

- New `Pool.blockioClass`: a containerd blockio class for every container in the runner pod, set as
  the pod annotation `blockio.resources.beta.kubernetes.io/pod`. The node's containerd turns the
  class into each container's cgroup `io.max` from the classes in its `blockio_config_file`, so a pool
  can hold its runners to, for example, a read-bandwidth ceiling per disk. One annotation covers the
  runner and the podman sidecar, where docker builds and job services do their IO, and the
  containers podman starts inside the sidecar sit below its cgroup. Tested on k3s v1.36.3's
  containerd v2.3.2: a class with `ThrottleReadBps: 500Mi` on two NVMe disks gave the container
  `io.max` `rbps=524288000` on both and held four readers to 513 MB/s per disk. The class must be
  defined on every node the pool runs on, because containerd refuses to create a container whose
  class it does not know (`no OCI BlockIO parameters for class`), and refuses any class when blockio
  is not configured, unless `ignore_blockio_not_enabled_errors` is set. Off unless set: a pool without
  it renders the same template as before.

- **Breaking:** the crates mirror now serves plain HTTP, with no TLS and no certificate. v0.7.1
  served `https://crates-mirror.<namespace>.svc.<clusterDomain>` with a CA the plugin made, and the
  job-started hook gave cargo that CA through `http.cainfo`. A tool with compiled-in TLS roots never
  saw it: cargo-semver-checks 0.50.0 failed with `invalid peer certificate: UnknownIssuer`
  (rust-fs-bcachefs run 46193715463). nginx now listens on 8080 without TLS, and the Service
  `crates-mirror` serves port 80. The index's `config.json` names
  `http://crates-mirror.<namespace>.svc.<clusterDomain>/crates/...` for downloads, and the hook
  writes `sparse+http://crates-mirror.<namespace>.svc.<clusterDomain>/index/` as cargo's source
  replacement. The hook writes no CA file and no `http.cainfo`. It still checks that the name
  resolves without search domains and that the mirror answers over HTTP, and it still sets
  `registry.default = "crates-io"`. A pool's NetworkPolicy now admits the mirror's pods on 8080, not
  8443. The mirror's `tls` resources (two PrivateKeys, the SelfSignedCert CA, the CertRequest and the
  LocallySignedCert) and the `crates-mirror-tls` Secret are deleted. cargo gets HTTP/1.1 only, with
  two connections to the mirror, so a cold fetch of a large lockfile can be slower.

  Schema changes:
  - Removed: the Controller's `cratesMirrorCaCertificate` output. A program that reads it no longer
    compiles.
  - Deprecated: `Pool.cratesMirror.caCertificate` is now optional and ignored. Remove it, and set
    `cratesMirror: {}` (or `{namespace}`).

- The default runner image now has QEMU (`qemu-system-x86` and `qemu-utils`). fs-linux-test-harness's
  `ci-setup-linux.sh` apt-installs exactly these before every KVM job, with 240 s per attempt. With
  QEMU's recommends that was about 200 packages, and on the I/O-starved Ryzen dpkg took 207 s when
  it passed. When it did not, the harness cut it off, and the retries failed with `Could not get lock
  /var/lib/dpkg/lock` or `dpkg was interrupted` (rust-fs-erofs run 46193723244). With the packages
  in the image, that apt-get install finds nothing to do (1 s in the image's build check). The image
  grows by 29.5 MB compressed (918.8 to 948.4 MB) and about 99 MiB unpacked. A pool that sets its own
  `image` is unaffected.

- The URLs jobs get for the crates mirror, the actions cache (`ACTIONS_RESULTS_URL`, and the
  server's own `API_BASE_URL`) and the registry mirror now name each Service fully,
  `<service>.<namespace>.svc.<clusterDomain>`, with a new `clusterDomain` input on the Controller
  and the Pool (default `cluster.local`). v0.7.0's `crates-mirror.arc-systems.svc` resolved only
  through the search domains, which musl does not use for a dotted name under the runner pods'
  `ndots:1`: cargo-semver-checks 0.50.0 (x86_64-unknown-linux-musl, from `taiki-e/install-action`)
  failed on the Ryzen with `failed to lookup address information: Name does not resolve` (rust-fs-xfs
  run 46193142616, rust-fs-squashfs run 46193150002), while the hook's check, curl on glibc, passed.
  Each cache's hook step now resolves the name it hands the job with a trailing dot
  (`getent ahosts <name>.`), so without search domains, and leaves cargo on crates.io, or the
  caches on GitHub, when it does not resolve. The crates mirror's certificate already covered the
  full name for `cluster.local`, and keeps the shorter names.

- `Controller.cratesMirror` and `Pool.cratesMirror`: a pull-through cache in the cluster for
  crates.io (nginx in front of index.crates.io and static.crates.io), over HTTPS with the plugin's
  own CA, so cargo gets HTTP/2. Each job's hook checks the mirror answers, then writes cargo's source
  replacement into the runner's work directory, with `registry.default = "crates-io"` so
  `cargo publish` still goes to crates.io. On the Ryzen, `cargo fetch` of a 1011-package lockfile in
  a job took 4.4-6.3 s through the mirror against 5.9-8.7 s from crates.io. A mirror that does not
  answer leaves cargo on crates.io.

- `Controller.actionsCache` and `Pool.actionsCache`: a GitHub Actions cache server in the cluster
  (falcondev-oss/github-actions-cache-server 10.0.2) for `actions/cache`, the `actions/setup-*`
  caches and everything else on `@actions/cache`: shared across a repository's workflows and runs at
  LAN speed, without GitHub's 10 GB a repository, and scoped per repository and branch as GitHub's
  service is, by the job's signed runtime token. The runner pod patches `Runner.Worker.dll` so
  `ACTIONS_RESULTS_URL` can be set, and each job's hook sets the server's URL when it answers;
  otherwise caches and artifacts go to GitHub.

- The default runner image now has Ruby (with bundler and headers) and lsof. fs-linux-test-harness
  boots its VM through `ruby scripts/qemu-artifacts.rb`, which calls lsof, and its smoke jobs on
  the Ryzen pools failed with `ruby: command not found` (run 46160731557). The image also gains
  the other CLI tools GitHub's ubuntu-24.04 image has and CI scripts call without installing:
  `python` (python-is-python3), `nc`, `ip`, `ping`, `dig`, `sqlite3`, `tree`, `bc`, `time`, `fuser`,
  `envsubst`, the autotools, bison, flex, m4, lz4, pigz, 7z, parallel, fakeroot, pipx and
  mikefarah's `yq`. A pool that sets its own `image` is unaffected.

- Every ConfigMap and Secret the plugin names itself (a pool's `arc-github`, `arc-runner-hooks` and
  `arc-runner-podman`, the registry mirror's config, the dashboard, the gate agent's token and pull
  Secrets) is now deleted before it is replaced. pulumi-kubernetes replaces them when their data
  changes, and creating the replacement first failed on the fixed name: v0.6.0's new
  `registries-mirror.conf` previewed as `configmaps "arc-runner-podman" already exists`.

- `Controller.registryMirror`: a pull-through cache in the cluster for public registries (docker.io,
  ghcr.io and quay.io by default; `upstreams`), and `Pool.registryMirror` to pull through it. Each
  runner pod's podman starts with empty storage, so every job pulled its images again, and a
  machine's runners share one IPv4 address and Docker Hub's 100 anonymous pulls an hour. On the Ryzen
  at 12 runners the quota ran out (`ratelimit-remaining: 0;w=3600`): podman's pull got
  `toomanyrequests` and rest-mail's E2E jobs failed at the next step with `image not known`. With the
  mirror each registry serves an image once, and cached pulls are faster. Anonymous only; items
  expire `ttl` (default 720h) after they were cached; one `size` (default 50Gi) volume. Pools without
  `registryMirror` are unchanged.
- The default runner image now has udev (`udevadm`), kmod (`modprobe`, `lsmod`), fdisk (`sfdisk`,
  `fdisk`) and acl (`setfacl`, `getfacl`), as GitHub's ubuntu-24.04 image does. KVM jobs failed in
  fs-linux-test-harness's `ci-setup-linux.sh` with `sudo: udevadm: command not found`. A pool that
  sets its own `image` is unaffected.
- `Pool.nodeSelector`: only nodes with these labels run the pool's runners. One pool per node lets the
  runner gate pick the node by picking the pool's label.

- **Changed:** with `Pool.maxRunnersAgent`, the agent's `maxRunners` has no cap (#22). The plugin marks
  the AutoscalingRunnerSet with `runners.antimatter.studios/max-runners-agent: "true"` instead of the
  `max-runners-ceiling` annotation, and `maxRunners` is the value a new scale set starts at, not a
  ceiling. Pulumi still ignores the live field after creation.
- **Removed:** `Pool.maxRunnersAgent.floor`, `AGENT_MAX_RUNNERS_FLOOR` in `GateAgent.maxRunnersSettings`,
  and `PROBE_FLOOR` and `PROBE_CEILING` in `probe.settings`, which the plugin now refuses. The only
  settings are how the loop reacts: pressure thresholds, rates and interval.
- The probe's ClusterRole lists `autoscalingrunnersets` cluster-wide, to bound its node's slots by the
  runner pods' requests. It writes none.
- **Changed:** the agent gets `patch` on `autoscalingrunnersets` only in `maxRunnersMode: apply`;
  `manageMaxRunners` with `dry-run` now grants `list` only.

- `GateAgent.probe`: runs `runner-gate probe` on every node (#23), dry run by default, with its
  `PROBE_*` settings in `probe.settings`. `probe.evict` (`off`, `dry-run` by default, `on`) is the
  youngest-runner eviction when memory runs out (#31); `on` grants `delete` on pods in the runner
  namespaces only.
- **Changed:** `GateAgent.manageSlots` now grants `patch` on `nodes/status` to the probe, not the
  agent, and turns the probe's `PROBE_SLOTS` to `apply`. It needs `probe.enabled`.
- `GateAgent.maxRunnersMode` (`off`, `dry-run`, `apply`) and `maxRunnersSettings`: the agent's live
  `maxRunners` (#26) from the probes' slots. `apply` needs `manageMaxRunners`, and is the default with
  it; `dry-run` grants only `list` on the scale sets.

- The default runner image now has the GitHub CLI (`gh`). Jobs that called it, release jobs among
  them, failed with `gh: command not found`. A pool that sets its own `image` is unaffected.
- The podman sidecar removes inherited default POSIX ACLs from its storage, `/home/runner/_work`
  and `/tmp` before podman starts. A default ACL makes the kernel ignore the creator's umask, so on a
  node whose k3s data sits under one (the Ryzen's `/mnt/storage`), files and sockets in job
  containers lost permission bits they asked for: dovecot's 0666 login socket came out 0664 and
  refused every IMAP client. Nodes without default ACLs are unchanged.

- `Controller.createNamespace`: set `false` to install into a namespace that already exists, which
  pulumi-kubernetes refuses to create. Default `true`. Setting it on a Controller that created its
  namespace deletes that namespace and everything in it.
- `Controller.priorityClassName` and `Controller.resources` for the controller manager pod, and
  `Pool.listenerPriorityClassName` and `Pool.listenerResources` for a pool's listener pod, so runners
  cannot starve them. All unset by default. `Controller.resources` replaces the controller's default
  requests and limits whole.
- `Pool.gateClaim` (`{agentNamespace}` or `{url}`): the plugin ships the runner-gate claim script,
  runs it after the fork check and before `hook.script`, and sets `RUNNER_GATE_URL`. It fails open
  when the gate cannot be reached. Pools no longer need their own copy of the script.
- `Controller.monitoring`: opt-in wiring for a scraper (#13): a `PodMonitor`, a `PrometheusRule`
  alerting on listeners that are not running or missing and on jobs queued without a runner, a
  Grafana dashboard ConfigMap, scrape annotations on the controller pod, and a NetworkPolicy that
  admits only the listed scrapers and the GateAgent to the metrics port. Setting it also serves the
  controller's own metrics. Off by default.
- `Pool.listenerScrapeAnnotations`: Prometheus scrape annotations on the pool's listener pod. Off
  by default.
- `Pool.maxRunnersAgent`: the runner-gate agent owns the pool's live `maxRunners`. `maxRunners`
  becomes the ceiling, published as the annotation `runners.antimatter.studios/max-runners-ceiling`;
  Pulumi creates the scale set at `floor` and then ignores the live field. Off by default.
- `GateAgent.manageMaxRunners`: grants the agent `list` and `patch` on `autoscalingrunnersets` in its
  runner namespaces only. Off by default.
- Component inputs a program may pass as Outputs now take them: `GateAgent.cluster`, `image`,
  `gateUrl`, `namespace`, `listenerNamespace`, `runnerNamespaces` and `imagePull` (each field, or the
  whole object as one secret Output); `Pool.app` (likewise), `env`, `hook.env`,
  `networkPolicy.gateAgentNamespace`, `gateClaim.url` and `gateClaim.agentNamespace`; and
  `Controller.monitoring.networkPolicy.gateAgentNamespace` and `monitoring.dashboard.namespace`.
  Before, an Output there (a secret, a Pool's namespace) failed the deployment at Construct:
  "copying input ...: expected destination type to implement pulumi.Input or pulumi.Output".
- Every other input is plain in the schema, so the SDK types it as a plain value and a program's type
  check refuses an Output there, instead of the deployment failing.
- CI's `integration` job deploys every component to a kind cluster with `pulumi up`, checks the
  result with kubectl (controller, scale set, runner pod template, network policies, agent RBAC),
  and checks that `pulumi destroy` leaves nothing behind. `tests/integration/run.sh` runs it locally.
- `Pool.slots`: each runner pod requests and limits one `runners.antimatter.studios/slot` (or
  `slots.resourceName`) on its runner container, so runners are placed only on nodes whose
  published slots have room. Off by default. Nodes advertise no slots until the runner-gate agent
  publishes them, so enable the agent first.
- `GateAgent.manageSlots`: grants the agent `patch` on `nodes/status`, and nothing else, to publish
  each node's slot count. Off by default.
- `GateAgent` admits only pool namespaces (labelled `github-runners.antimatter.studios/pool`, which
  `Pool` now sets) to its port 8080, on by default; `networkPolicy.allow` adds sources and
  `networkPolicy.enabled: false` opts out. A pool's `networkPolicy` now lets its runners reach the
  agent, in `networkPolicy.gateAgentNamespace` (default `arc-systems`).
- `Pool.dockerMemoryRequest`: the Docker sidecar's memory request (default 128Mi). Docker builds and job
  services run in the sidecar, so under the kubelet's LimitedSwap its request is what sizes its swap.
- `Controller.prePull`: an optional DaemonSet that keeps the runner and podman images (or the
  listed `images`) on every node, so pools scaling from zero skip the image pull.
- `Pool.env`: every job's default environment, e.g. parallelism hints (GOMAXPROCS, CARGO_BUILD_JOBS,
  FLTH_RESOURCE_PROFILE) so jobs without CPU limits stop sizing themselves to the whole node.
- Runner pods have no CPU or memory limit unless a pool sets one; the memory limits that defaulted
  to 4Gi on the runner and the podman sidecar are gone. Disk (ephemeral-storage) limits stay.
- The plugin, `pulumi-resource-github-runners`, with a generated TypeScript SDK
  (`@antimatter-studios/github-runners`).
- `ForkPrApproval`: an organisation's fork pull request approval policy. Deleting it leaves the
  setting as it is.
- `Controller`: Actions Runner Controller for one cluster, installed as a Helm release so its CRDs
  exist before it starts, with listener metrics for the runner-gate and device plugins (FUSE, KVM).
- `Pool`: one organisation's runners on one machine, with an optional runner group.
  The pod is antimatter-vps's design: rootless podman sidecar, `hostUsers:
  false`, `ndots: 1`, a digest-pinned runner image, device-plugin resources, optional hard topology
  spread, and every size as an input, including pod-level resources. The job-started hook refuses
  forks by default and can add the pool's own script; a NetworkPolicy option keeps runners off
  private addresses.
- Pool credentials now favour a GitHub App, with a PAT as an alternative. The same credential
  manages the runner group. Manage fork pull request approval with the standalone resource.
- Runners wait for the podman socket before starting. Pod-level CPU and memory limits take
  precedence over the corresponding container limits.
- `GateAgent` reports a cluster's runner pools to the public runner-gate and serves the in-cluster
  claim endpoint using a dedicated ServiceAccount with list-only permissions. Like runner pods, the
  agent requests CPU and memory but has no limit.
