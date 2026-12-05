# pulumi-pipeline-runners

A Pulumi provider plugin, written in Go, for self-hosted GitHub Actions runners on Kubernetes. Each
cluster that runs runners gets them the same way: Actions Runner Controller, one runner pool per
organisation and machine, Docker for jobs without privileged containers, and a job-started hook
chosen per pool. Gitea Actions runners come from the same plugin, as `GiteaRunnerPool`.

The design, its rules and the order of work are in the tracking issue,
[#1](https://github.com/antimatter-studios/pulumi-pipeline-runners/issues/1).

## Resources

| Type | What it is |
|---|---|
| `Controller` (component) | ARC's controller for one cluster, as a Helm release, with listener metrics and optional device plugins offering host devices as `devic.es/<name>`. |
| `Controller.createNamespace` | Default `true`. `false` installs into an existing `namespace` (it must exist) and creates no Namespace resource. Setting it on a Controller that created its namespace deletes that namespace and everything in it. |
| `Controller.monitoring` | Optional PodMonitor, alert rules, Grafana dashboard, scrape annotations and metrics NetworkPolicy; see [Monitoring and alerts](#monitoring-and-alerts-13). |
| `Controller.prePull` | Optional DaemonSet that keeps runner images on every node, so a pod scaled from zero does not wait for its pulls. `{}` pre-pulls the default runner and podman images; list a pool's own `image` in `images` if it sets one. Each image runs `true` once as an unprivileged init container, then the pod idles on `pause` with tiny requests and a 32Mi memory limit. `priorityClassName` is optional. |
| `Controller.registryMirror` | Optional pull-through cache for public registries, in the controller's namespace: see [Registry mirror](#registry-mirror). |
| `Controller.cratesMirror` | Optional pull-through cache for crates.io, in the controller's namespace, over plain HTTP: see [Crates mirror](#crates-mirror). |
| `Controller.actionsCache` | Optional GitHub Actions cache server, in the controller's namespace: see [Actions cache](#actions-cache). |
| `Controller.swapPlugin` | Optional containerd NRI plugin on every node, `{image}` pinned by digest, that gives the containers of pools with `swapPerContainer` exactly that much swap: see [Swap per container](#swap-per-container). |
| `Controller.priorityClassName`, `Controller.resources` | The controller manager pod's PriorityClass and its requests and limits. See [Priority and resources](#priority-and-resources-of-arcs-own-pods). |
| `Pool` (component) | One organisation's runners on one machine, named `<machine>-<os>-<arch>`: credentials, runner group, scale set, the rootless podman sidecar, the job-started hook and an optional NetworkPolicy. |
| `Pool.gateClaim` | `{agentNamespace: "arc-systems"}` or `{url: "..."}`, exactly one. Every job claims its runner-gate reservation before its first step: fork check, then claim, then `hook.script`. The plugin ships the claim script and sets `RUNNER_GATE_URL` (`http://runner-gate-agent.<agentNamespace>.svc:8080`). A gate that cannot be reached lets the job run; an expired reservation fails it. Off unless set. `agentNamespace` is also the default for `networkPolicy.gateAgentNamespace`; a pool using `url` with a `networkPolicy` must make sure the policy lets its runners reach that address. |
| `Pool.registryMirror` | `{}`, or `{namespace, upstreams}` (defaults `arc-systems` and docker.io, ghcr.io, quay.io): the podman sidecar pulls those registries' images through that Controller's `registryMirror`, and goes to each registry itself when the mirror cannot answer. Off unless set. With a `networkPolicy`, the runners may reach the mirror's pods whether or not this is set. |
| `Pool.cratesMirror` | `{}`, or `{namespace}` (default `arc-systems`): every job's cargo fetches crates.io through that Controller's `cratesMirror`, when it answers. Off unless set. With a `networkPolicy`, the runners may reach the mirror's pods on 8080 whether or not this is set. `caCertificate` (v0.7) is deprecated and ignored. |
| `Pool.actionsCache` | `{}`, or `{namespace}` (default `arc-systems`): every job's caches go to that Controller's `actionsCache`, when it answers. Off unless set. With a `networkPolicy`, the runners may reach the server's pods whether or not this is set. |
| `Pool.blockioClass` | A containerd blockio class for every container in the runner pod, set as the pod annotation `blockio.resources.beta.kubernetes.io/pod`: the runner, its podman sidecar and the containers podman starts. containerd turns the class into each container's cgroup `io.max`, e.g. a read-bandwidth cap per disk, from the classes in its `blockio_config_file` (`[plugins.'io.containerd.service.v1.tasks-service']`). Define the class on every node first: containerd refuses to create a container with a class it does not know, and with any class at all when blockio is not configured, unless `ignore_blockio_not_enabled_errors` is set. Off unless set. |
| `Pool.swapPerContainer` | The swap every container of the runner pod gets, e.g. `1Gi`, in place of LimitedSwap's share of its memory request. Set as the pod annotation `runners.antimatter.studios/swap-per-container` (bytes), which the Controller's `swapPlugin` applies. Off unless set: see [Swap per container](#swap-per-container). |
| `GithubRunnerPool.vm` | `{image, basePath, cpus?, memoryMiB?, timeout?}`: run each job in a throwaway copy of a QEMU guest, Windows on a Linux node, instead of the runner container. The pod is a launcher, fs-windows-test-harness's `vm-runner` image, pinned by digest. It mounts the node's published base read-only (`basePath`, from `local-vm.py publish-base`) and hands the guest ARC's JIT configuration, the job-started hooks (fork check, gate claim) and the jobs' `env`. It gets a fixed, Guaranteed share: `cpus` (default 4), and `memoryMiB` (default 6144) plus 1024 MiB for QEMU. The pool needs `/dev/kvm` from `devices`, e.g. `{"devic.es/kvm": "1"}`. Settings for the runner container, its podman sidecar, the cache hooks and `maxRunnersAgent` are refused. Off unless set. |
| `ForkPrApproval` | An organisation's "Approval for running fork pull request workflows from contributors" setting. Deleting the resource leaves the setting as it is, so removing it never loosens an organisation. |

## Using it

Not on npm. Build the plugin from a checkout, install it as the development version, and link the
SDK:

```sh
cd provider && go build -o bin/pulumi-resource-pipeline-runners ./cmd/pulumi-resource-pipeline-runners
pulumi plugin install resource pipeline-runners 0.0.0-dev -f bin/pulumi-resource-pipeline-runners
```

```json
"@antimatter-studios/pipeline-runners": "link:../pulumi-pipeline-runners/sdk/nodejs"
```

and run `pnpm install --frozen-lockfile` in this checkout too, so the SDK's own import of
`@pulumi/pulumi` resolves (the root `package.json` exists only for that).

Releases attach the plugin for darwin-arm64, linux-amd64 and linux-arm64 to a GitHub release, which
Pulumi downloads by itself when a program pins that version.

### Network policies

`GateAgent` forwards every claim with its own token, so by default a NetworkPolicy admits only
namespaces labelled `github-runners.antimatter.studios/pool` to its port 8080. `Pool` puts that label
on its namespace. Other sources, such as a metrics scraper or a runner namespace no `Pool` created,
go in `networkPolicy.allow`; `networkPolicy.enabled: false` removes the policy. The agent's own
egress is not restricted. Both policies need a network plugin that enforces NetworkPolicy.

A pool with a `networkPolicy` always lets its runners reach the agent in `arc-systems` on port 8080.
Set `networkPolicy.gateAgentNamespace` when the agent runs elsewhere.

### Registry mirror

Every runner pod's podman starts with empty image storage, so every job pulls each image it uses
from its registry again. Docker Hub allows 100 anonymous pulls an hour per IPv4 address, which all
of a machine's runners share; on the Ryzen at 12 runners that ran out, and jobs failed with
`toomanyrequests`. `Controller.registryMirror` caches public images in the cluster, so each
registry serves an image once and the runners pull it from the LAN, which is also faster (on the
Ryzen a cached pull took a third to a half of a direct one).

- **One registry container per upstream.** distribution's proxy mode takes one upstream, so the pod
  runs one distribution 3.1.2 container per entry of `upstreams` (default docker.io, ghcr.io,
  quay.io), each with its own config file, port and directory on the shared volume, behind its own
  Service `registry-mirror-<host with dashes>:5000`, e.g.
  `registry-mirror-ghcr-io.arc-systems.svc.cluster.local:5000`. ClusterIP only, plain HTTP.
- **Anonymous only.** The mirror holds no upstream credentials, so it cannot hand a private image to
  every pod in the cluster. For an image it cannot fetch anonymously it answers 404, and podman then
  tries the registry itself, with the job's own credentials.
- **Expiry: `ttl`, default `720h` (30 days), counted from when an item was cached.** distribution
  3.1.2 sets an item's expiry when it fetches it from the upstream, and a cache hit does not move it
  (`proxyBlobStore.ServeBlob` and `proxyManifestStore.Get` schedule only after a remote fetch). So it
  is not "30 days unused": an image in constant use is fetched again once every 30 days. `0` keeps
  everything. Tags are not cached for long either way: a pull by tag asks the upstream for the
  tag's digest each time, which Docker Hub does not count as a pull.
- **Size: `size`, default `50Gi`,** one PersistentVolumeClaim for all upstreams. Whether that is a
  limit is up to the StorageClass: k3s's local-path makes a plain directory and enforces nothing.
  `storageClassName` picks the class.

Pools opt in with `Pool.registryMirror`: a `registries.conf.d` drop-in in the podman sidecar lists
each mirrored registry with its cache as the first mirror and the registry itself as the location.

### Crates mirror

Every runner pod starts with an empty `CARGO_HOME`, so every Rust job downloads its whole lockfile
from crates.io again: one sparse-index file per crate and every `.crate`. `Controller.cratesMirror`
is nginx's `proxy_cache` in front of `index.crates.io` and `static.crates.io`, as the Service
`http://crates-mirror.<namespace>.svc.<clusterDomain>` (port 80, the pod's 8080).

- **Plain HTTP, no certificate.** v0.7.1 served HTTPS with the plugin's own CA, which the hook
  handed cargo. A tool with compiled-in TLS roots never sees that CA: cargo-semver-checks 0.50.0
  failed with `invalid peer certificate: UnknownIssuer`. Over plain HTTP no client checks a
  certificate. The mirror is reachable only inside the cluster, and crates.io itself is still
  fetched over HTTPS, with its certificate checked. cargo gets HTTP/1.1 only, with two connections
  to the mirror, so a cold fetch of a large lockfile can be slower than from crates.io.
- **Index:** each crate's index file is used for `indexTtl` (default `1m`), then served stale while
  nginx asks crates.io again in the background, so a version published within the TTL can be
  missing for one more job. The mirror serves its own `config.json`, whose `dl` points back at the
  mirror, so the `.crate` downloads go through it too.
- **Crates:** a `.crate` never changes, so `ttl` (default `720h`) is how long one nobody downloads
  stays. nginx keeps the cache under 90% of `size` (default `20Gi`), least recently used out first.
  If crates.io fails, cached files still answer.
- **Anonymous only**, like the registry mirror: crates.io is public and the mirror holds no token.

Pools opt in with `Pool.cratesMirror`. Each job's hook checks that the mirror's name resolves
without search domains and that the mirror answers, then writes
cargo's source replacement into `/home/runner/_work/.cargo/config.toml` (cargo reads source
replacement only from config files). That is the parent of every checkout, so it covers every step
and container jobs (`/__w`), and a repository's own `.cargo/config.toml` is nearer and wins. It is
not `~/.cargo`, which jobs cache with `actions/cache` and restore on runners without the mirror. The
config also sets:

- `registry.default = "crates-io"`. With crates-io replaced, a plain `cargo publish` (or `yank`,
  `owner`) refuses: `crates-io is replaced with remote registry crates-mirror; include --registry
  crates-io`. The default counts as `--registry crates-io`, so publishing still goes to crates.io,
  with `CARGO_REGISTRY_TOKEN` as before.

The hook writes no CA file and no TLS setting (`http.cainfo`, `CARGO_HTTP_CAINFO` and the like), so
cargo and every other tool keep their own CA store.

A mirror that does not answer leaves cargo on crates.io, and the job runs as without it.

### Service names

The URLs jobs get for the registry mirror, the crates mirror and the actions cache name each
Service fully, `<service>.<namespace>.svc.<clusterDomain>`, with `clusterDomain` an input on the
Controller and the Pool (default `cluster.local`; both must match the cluster's). Runner pods use
`ndots:1`, so a dotted name is looked up as given first. glibc then falls back to the search
domains, but musl does not search a name with that many dots at all: with v0.7.0's
`crates-mirror.arc-systems.svc`, cargo-semver-checks (a static musl binary from
`taiki-e/install-action`) failed with `failed to lookup address information: Name does not resolve`
while the hook's own curl, on glibc, reached the mirror. Each cache's hook step therefore resolves
the name it hands the job with a trailing dot (`getent ahosts <name>.`), so without search domains,
before anything else, and leaves the job on crates.io or GitHub's cache when it does not resolve.

### Actions cache

`Controller.actionsCache` runs [falcondev-oss/github-actions-cache-server](https://github.com/falcondev-oss/github-actions-cache-server)
10.0.2 as the Service `actions-cache.<namespace>.svc.<clusterDomain>:80`. `actions/cache`, the `actions/setup-*`
caches and anything else built on `@actions/cache` save and restore there instead of GitHub's
service: at LAN speed, shared across a repository's workflows and runs, and without GitHub's 10 GB a
repository. It speaks the cache's v2 Twirp API, the only one GitHub still serves, and forwards the
rest of the results service, such as artifacts, to GitHub.

- **Scope, as on GitHub.** Every request carries the job's runtime token, a JWT GitHub signs. The
  server verifies it against `token.actions.githubusercontent.com`'s keys and keys every entry by the
  token's `repository_id` and cache scopes (the `ac` claim: the job's own ref, which it may write,
  and the refs it may read). A job cannot restore or overwrite another repository's caches, nor
  write to another branch. On the Ryzen, repository A's cache was restored by A's other workflow,
  repository B missed the same key, B's save under that key did not change what A restored, and a
  request with no token, a garbage token or an unsigned one got 401 (2026-11-28).
- **Storage:** SQLite and files on one volume of `size` (default `50Gi`). The server keeps finalized
  entries under 90% of it (`CACHE_MAX_SIZE_BYTES`), least recently used first; local-path does not
  enforce a volume's size, so this is the limit. An entry nobody saves or restores for `ttl`
  (default `720h`, 30 days as for the registry mirror; GitHub keeps 7) goes.

Pools opt in with `Pool.actionsCache`. The runner gives every action `ACTIONS_RESULTS_URL` from the
job message, after the job's own environment, so nothing a job or the pod sets reaches an action.
The pod's start therefore patches `Runner.Worker.dll` as the server's documentation describes: the
UTF-16 string `ACTIONS_RESULTS_URL` becomes `ACTIONS_RESULTS_ORL`, the same length, so the runner
sets a name nobody reads. The pod sets `ACTIONS_RESULTS_URL` to GitHub's own
(`https://results-receiver.actions.githubusercontent.com/`, the value the runner would set), and each
job's hook replaces it with the server's through `GITHUB_ENV` when the server answers. A server that
is down costs a job nothing: its caches and artifacts go to GitHub as without the cache. ARC
registers runners with self-update off, so the patch stays; a runner image whose string differs
leaves the runner unpatched, and caches go to GitHub.

### Swap per container

With `memorySwap.swapBehavior: LimitedSwap`, the kubelet gives each container swap in proportion to
its memory request: request ÷ node RAM × node swap. A runner pod requests little and uses a lot, so
it gets little: the runner's and the podman sidecar's 128Mi each, on a node with 30.2Gi of RAM and
72Gi of swap, is about 305Mi per container. `Pool.swapPerContainer: "1Gi"` gives each of them 1Gi
instead.

The pool sets the pod annotation `runners.antimatter.studios/swap-per-container` to the size in
bytes. `Controller.swapPlugin` runs `nri-runner-swap` (provider/cmd/nri-runner-swap) as a DaemonSet
in the controller's namespace. It registers with each node's containerd over its NRI socket,
`/var/run/nri/nri.sock`, so it needs no containerd restart or configuration: NRI is on by default
from containerd 2.0. For every container of an annotated pod it sets the cgroup's
`memory.swap.max`:

- on CreateContainer, before the container starts;
- on UpdateContainer, so an in-place resize does not bring back the kubelet's share;
- when it connects, for containers that already run, e.g. those created before it was deployed or
  while it restarted.

It sets the unified cgroup v2 resource `memory.swap.max`, the key the kubelet itself sets swap
through, rather than the OCI `memory.swap` field: runc writes the unified keys after the OCI memory
fields, so the plugin's value is the one the container gets. The OCI field is memory+swap, needs a
memory limit to express a swap size, and NRI's spec generator ignores a swap adjustment anyway.
`memory.swap.max` is the swap alone, with or without a memory limit.

Containers of other pods are never touched, so the cluster's own services keep the kubelet's swap.
The plugin never fails a container: a malformed annotation is logged and ignored, and a node where
the plugin is down, hung or not deployed starts containers with the kubelet's swap. Every change is
logged with the container, pod, namespace and bytes:

```
info: create: container runner in pod arc-runners-ryzen/ryzen-linux-x64-abcde-runner-xyz: memory.swap.max 319815680 -> 1073741824 bytes (memory limit 4294967296)
```

The plugin runs as root in the node's user namespace, because the NRI socket is root's with mode
0600, but with every capability dropped, no privilege escalation, a read-only root, the runtime's
seccomp profile, no service account token, and only `/var/run/nri` mounted. It tolerates every
taint; `nodeSelector` narrows it to some nodes, and `priorityClassName` defaults to
`system-node-critical`.

The image is `ghcr.io/antimatter-studios/nri-runner-swap:<commit>@sha256:<digest>`, which
[the nri-runner-swap-image workflow](.github/workflows/nri-runner-swap-image.yml) publishes on every
change to the plugin on main and prints in its run summary.

### Priority and resources of ARC's own pods

Runners can starve the controller and the listeners that hand them jobs. Give both a high
PriorityClass, which must already exist, and measured requests:

```ts
new GithubRunnerController("arc", {
    priorityClassName: "infra-critical",
    resources: { cpuRequest: "50m", memoryRequest: "128Mi" },
});

new GithubRunnerPool("acme", {
    // ...
    listenerPriorityClassName: "infra-critical",
    listenerResources: { cpuRequest: "10m", memoryRequest: "64Mi" },
});
```

Both resource blocks also take `cpuLimit` and `memoryLimit`. By default the controller requests 100m
CPU and 128Mi with limits of 500m and 512Mi; `resources` replaces that block whole, so a limit left
out is no limit. Listeners have no PriorityClass, requests or limits by default.

The listener settings are per pool because ARC's controller chart has none for listeners: only a
scale set's `listenerTemplate` reaches a listener pod.

### Runner slots (load-aware capacity, #22)

`Pool.slots: {enabled: true}` makes each runner pod's runner container request and limit one
`runners.antimatter.studios/slot`, an extended resource that each node advertises from its measured
load. The scheduler places a runner pod only on a node with a free slot; a pod with none stays
Pending and its job waits at GitHub. Lowering a node's count never evicts a running pod, it only
stops new placements.

The GateAgent's probe publishes the count on each node, which needs `GateAgent.probe.enabled` and
`GateAgent.manageSlots: true` (the probe's RBAC gains `patch` on `nodes/status`, nothing more). The
plugin does not seed the count: a node without the probe advertises no slots, so a pool with slots
enabled never lands there by accident. Enable the probe, let it publish, then enable `slots` on the
pools that should follow it. All of it is off by default.

### The node probe (load-aware capacity, #23 and #31)

`GateAgent.probe: {enabled: true}` runs `runner-gate probe`, a DaemonSet (`runner-gate-probe`, in the
agent's namespace) on every node, whatever its taints. Each probe reads its node's pressure-stall
figures, free memory and swap, the runner pods on it and the queued jobs, and works out the node's
runner slots, AIMD-style: a step more while everything is calm and jobs wait, a share less on a
spike. Without `manageSlots` it only logs its decisions and serves them on `/metrics` (dry run).
The agent reads every probe's slots and reports them to the gate (gate rule `LOAD_RULE=slots`).

- `probe.evict`: `off`, `dry-run` (default; log which runner would be evicted) or `on`. When memory
  runs out the probe deletes the youngest runner pod (a pod still starting first), one at a time,
  before systemd-oomd or the kernel choose their own victim. `on` grants `delete` on pods in
  `runnerNamespaces` only.
- `probe.settings`: how the probe reacts, as `PROBE_*` strings: pressure thresholds, increase step,
  decrease factor, cooldowns, interval and the eviction triggers. No slot counts: the probe takes its
  bounds from the node (its allocatable over a runner pod's requests), and the plugin refuses
  `PROBE_FLOOR` and `PROBE_CEILING`. Every setting and its default
  is in antimatter-vps `docs/runner-gate.md` ("Node probe").
- RBAC, its own ServiceAccount: `list pods` in the listener and runner namespaces, `get nodes`.

### Monitoring and alerts (#13)

The listeners always serve metrics on `:8080/metrics`, but nothing scrapes or alerts on them by
itself. `Controller.monitoring` wires that up. All of it is off by default. Setting the block, even
as `{}`, also serves the controller's own metrics on its pod's port 8080, and creates nothing else.
It needs `listenerMetrics` left on.

```ts
new GithubRunnerController("arc", {
    monitoring: {
        podMonitor: {},
        alerts: { poolIds: ["acme"] },
        dashboard: {},
        networkPolicy: {
            allow: [{
                namespaceLabels: { "kubernetes.io/metadata.name": "monitoring" },
                podLabels: { "app.kubernetes.io/name": "prometheus" },
            }],
        },
    },
});
```

| Option | What it creates | Needs |
|---|---|---|
| `podMonitor` | A `PodMonitor` for the controller and listener pods, with `honorLabels`, so a metric's `namespace` stays the pool's namespace. `labels` and `interval` are optional. | The Prometheus Operator's CRDs. |
| `alerts` | A `PrometheusRule` with the alerts below. `labels`, `listenerFor` (default `5m`) and `queuedFor` (default `10m`) are optional. | The Prometheus Operator's CRDs. |
| `dashboard` | A ConfigMap labelled `grafana_dashboard: "1"`: assigned and running jobs, registered and idle runners, job startup and execution durations. `namespace` and `labels` are optional. | Grafana's dashboard sidecar. |
| `scrapeAnnotations` | `prometheus.io/scrape`, `port` and `path` annotations on the controller pod. `Pool.listenerScrapeAnnotations` does the same for a pool's listener. | A scraper that discovers pods by these annotations. |
| `networkPolicy` | An ingress policy on the controller and listener pods: port 8080 from the `allow` sources and the GateAgent only. `gateAgentNamespace` defaults to `arc-systems`. | A network plugin that enforces NetworkPolicy. |

The component does not look for the CRDs: asking for a `PodMonitor` or `PrometheusRule` on a cluster
without them fails the deployment. Use either the `PodMonitor` or the annotations for one Prometheus,
not both, or every series is scraped twice.

| Alert | Fires when | Severity |
|---|---|---|
| `ARCListenerNotRunning` | The controller reports a listener pod as not running for `listenerFor`. | critical |
| `ARCListenerMissing` | A pool in `poolIds` has had no listener metrics for `listenerFor`: the listener never started, is gone or is not scraped, or the controller is down and has not replaced it. | critical |
| `ARCJobsQueuedWithoutRunner` | Jobs assigned to a pool have not been running for `queuedFor`. | warning |

- List every pool in `alerts.poolIds`. A listener that never started, for example because of a bad
  credential, has no series for the other two alerts to read.
- A job waiting at GitHub because the pool is already at `maxRunners` is not assigned to the pool,
  so the queued alert does not see it.
- After a pool is removed, the controller can keep reporting its listener as not running until the
  controller restarts.
- Delivery (email, webhook, an uptime service's heartbeat) is the Alertmanager's configuration, not
  the plugin's.

The GateAgent's port 8080 has its own policy. To let a scraper reach it, add the scraper to the
GateAgent's `networkPolicy.allow`, with the same `namespaceLabels` and `podLabels` as above. The
`PodMonitor` here does not select the agent.
### Live maxRunners (load-aware capacity, #22)

`Pool.maxRunnersAgent: {enabled: true}` hands the pool's live `maxRunners` to the runner-gate agent,
which grows and shrinks it with the machines' load. Nothing caps it: there is no ceiling to declare.

- The plugin marks the AutoscalingRunnerSet with the annotation
  `runners.antimatter.studios/max-runners-agent: "true"`. The agent manages only the scale sets that
  carry it.
- `maxRunners` is only where a new scale set starts (default 1, or `minRunners` if higher). It is not
  a ceiling, and a later change to it is not applied.
- Every deploy keeps the live value. During preview and update the plugin reads the
  AutoscalingRunnerSet's live `spec.maxRunners` (`actions.github.com/v1alpha1`, the scale set's name in
  the pool's namespace) and renders exactly that value, so the Helm upgrade writes back what is already
  there. Helm cannot skip one field, and `maxRunners` is never left out of the values: ARC reads a
  missing `maxRunners` as unlimited, and the upgrade would delete the live field. When the scale set
  does not exist yet, the deploy renders the start value. A pool switched over keeps its current live
  value.
- The plugin reads the cluster through the pool's kubernetes provider: the `kubeconfig`, `context` and
  `cluster` of the provider given to the Pool, or else the stack's `kubernetes:*` config and the
  default kubeconfig, as pulumi-kubernetes reads them. A failed read stops the deploy with an error
  rather than guess a value. The agent may change the value between the read and the upgrade; the
  upgrade then writes back the value read, and the agent corrects it on its next pass.
- A preview shows a change to the release's `values.maxRunners` whenever the agent has moved the value
  since the last deploy; the upgrade only writes back the live value.
- The integration test writes a value as the agent does, upgrades the release, and checks it is kept.

The agent applies `spec.maxRunners` with server-side apply under its own field manager
(`runner-gate`). Helm last wrote the field, so the agent's first apply has to force ownership. It
needs `GateAgent.manageMaxRunners: true`: `list` and `patch` on `autoscalingrunnersets` in
`runnerNamespaces` only, and `patch`, `create` and `delete` only in `apply` mode. RBAC cannot narrow
`patch` to one field; the agent's code writes `spec.maxRunners` alone. `create` and `delete` are for the
gate's Start now sets (`<pool>-now`): copies of a pool's set, made for one started job and deleted once it
has run; the agent deletes only sets carrying the `runner-gate.antimatter-studios.com/now` label. Both are off by default, and without them Pulumi owns
`maxRunners` as before.

The agent follows the probes' slots, so it needs `probe.enabled`. The probe lists the scale sets
cluster-wide (its ClusterRole), to bound its node's slots by the runner pods' requests; it writes none.
`GateAgent.maxRunnersMode` is `off`, `dry-run` (log each change it would make; RBAC `list` only) or
`apply` (needs `manageMaxRunners`, and is the default with it). `GateAgent.maxRunnersSettings` takes only
how the agent reacts: `AGENT_MAX_RUNNERS_STEP` (1, the most one change raises a pool) and
`AGENT_MAX_RUNNERS_INTERVAL` (1m, the least time between two changes of a pool).

### Pool credentials

Set exactly one of `app` or `token` on each pool. The recommended credential is a GitHub App
with `appId`, `installationId` and a secret PEM `privateKey`. A secret fine-grained PAT
(`token`) is also supported. The pool uses its credential for ARC and, if configured, to create
its `runnerGroup`. Runner groups require an organisation `configUrl`. The App needs only the
organisation **Self-hosted runners: write** permission for runner group management.

Manage the organisation's fork pull request approval policy with the standalone
`ForkPrApproval` resource.

## Gitea runners

ARC cannot drive Gitea's runners, which speak another protocol, so `GiteaRunnerPool` shares
`Pool`'s pod design and not its controller. It needs no `Controller`.

```ts
new githubRunners.GiteaRunnerPool("gitea-runners", {
    poolId: "ryzen",
    instanceUrl: "https://git.example.com",
    scope: "repo", // instance, org, user or repo
    owner: "acme",
    repo: "server",
    registrationToken: config.requireSecret("giteaRegistrationToken"),
    replicas: 2,
    capacity: 1,
    env: { GOMAXPROCS: "2" },
}, { provider: kubernetes });
```

Each pool gets a namespace `gitea-runners-<poolId>`, a Secret with the token, a ConfigMap with the
runner's configuration and a StatefulSet whose runners register as `<poolId>-0`, `<poolId>-1`, ...
Each runner keeps its registration on its own `/data` claim, so a restart does not register again.
A new instance or scope does. Runners removed by scaling down stay listed in Gitea until deleted
there, and their claims are deleted with them.

### Registration token

Mint it for the pool's scope, with a credential that administers that scope:

```sh
curl -X POST -H "Authorization: token $GITEA_API_TOKEN" \
  https://git.example.com/api/v1/repos/{owner}/{repo}/actions/runners/registration-token
```

| `scope` | Inputs | Endpoint under `/api/v1` |
|---|---|---|
| `repo` | `owner`, `repo` | `/repos/{owner}/{repo}/actions/runners/registration-token` |
| `org` | `owner` | `/orgs/{org}/actions/runners/registration-token` |
| `user` | `owner` | `/user/actions/runners/registration-token`, asked as that user |
| `instance` | none | `/admin/actions/runners/registration-token` |

The pool's `registrationTokenEndpoint` output is the full URL. One token registers any number of
runners. It is read only when a runner registers, by an init container, so no job can read it.

### Job modes

A label decides where its jobs run. **Both modes are supported, and neither is proven on a cluster
yet: prove the one you mean to use on a pool before moving real jobs to it.**

**`docker://` labels (default).** `ubuntu-latest:docker://<image>` runs each job in a container of
that image, started through the Docker socket of the sidecar. Each StatefulSet ordinal keeps the
sidecar's images on its own volume (`engineStorageSize`, default 20Gi), so a restart pulls nothing
again. Nothing prunes that volume: run `docker system prune` from a scheduled workflow, or delete
the claim when it fills. `persistentEngineStorage: false` uses an `emptyDir` instead.

**`:host` labels.** `linux:host`, or a bare `linux`, runs the steps in the runner container. The
sidecar serves the `docker` CLI and jobs that set `container:`. The runner (2.0.1) starts a job's
`services:` only when the job also sets `container:`; a host job starts what it needs with
`docker run`. Host labels need `image`: one built on
[antimatter-studios/actions-runner-image](https://github.com/antimatter-studios/actions-runner-image),
plus `gitea-runner`, `tini` and a `node` on `PATH` for JavaScript actions.

```dockerfile
FROM ghcr.io/antimatter-studios/actions-runner:2.338.2-31c1bb8@sha256:5500713dffc79e980dbba54f9bd4b91f4f6d911caa163db49fcc70291773bd5f
USER root
RUN apt-get update && apt-get install -y --no-install-recommends tini && rm -rf /var/lib/apt/lists/*
COPY --from=docker.gitea.com/runner:2.0.1 /usr/local/bin/gitea-runner /usr/local/bin/gitea-runner
COPY --from=docker.io/library/node:24-bookworm-slim /usr/local/bin/node /usr/local/bin/node
USER runner
```

Push it to a registry and give the pool its digest.

### The Docker sidecar

`engine: "podman"` (default) is the rootless podman sidecar `Pool` uses, with `hostUsers: false`
and no privileged container. It needs Kubernetes user namespaces, and storage classes for both
claims that support idmapped mounts (and overlayfs, for the engine's). Its default image is podman
5.8, not `Pool`'s 6.x: 6.1.3 fails every `uses:` step of a `docker://` job.

`engine: "dind"` is Docker in a privileged container, for a cluster or a job rootless podman cannot
serve.

### Scheduling and permissions

- No CPU or memory limits unless `runnerResources` or `engineResources` set them. Ephemeral storage
  limits stay.
- Runners spread evenly across nodes, hard: with a node down, a runner that would unbalance the
  others stays Pending. `topologySpread: false` removes the constraint. `nodeSelector` and
  `priorityClassName` are optional.
- No Kubernetes API token is mounted, and the pool creates no ServiceAccount, role or binding. Jobs
  that deploy need `automountServiceAccountToken: true`, and usually a `serviceAccountName` that you
  create in the pool's namespace with only the rights those jobs need. Every job of the pool can
  read that token.
- `updatePartition` keeps the runners below an ordinal on their old pod spec, so a deploy running on
  them does not restart them.
- There is no NetworkPolicy and no fork guard: do not give a pool to repositories whose pull
  requests you do not trust.

### Later

This version is a fixed number of long-lived runners. The next step is ephemeral runners
(`gitea-runner register --ephemeral`, one job each) started by a poller of the instance's queued
jobs, taking node slots from the same budget as `Pool`'s runners (#22-#28, `Pool.slots`).

## Developing

- `cd provider && go vet ./... && go test -race ./...`
- `scripts/gen-sdk.sh` after any change to a resource: CI fails when `sdk/nodejs` is stale.
- `tests/integration/run.sh` deploys every component to a throwaway kind cluster, checks it with
  kubectl and destroys it (needs Docker, kind, kubectl, jq and `pnpm install --frozen-lockfile`).
  CI runs it as the `integration` job.
- Every change adds a line under `## Unreleased` in CHANGELOG.md. Commit subjects are
  conventional (`feat:`, `fix:`), which decides the next version.
