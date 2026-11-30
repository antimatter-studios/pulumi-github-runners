import * as pulumi from "@pulumi/pulumi";
import * as inputs from "../types/input";
export interface ActionsCacheArgs {
    /**
     * The cache server image (falcondev-oss/github-actions-cache-server 10 or later), pinned by digest. Default: 10.0.2.
     */
    image?: string;
    /**
     * The cache server pod's PriorityClass. Default: none. The class must exist.
     */
    priorityClassName?: string;
    /**
     * The cache volume's size. Default 50Gi. The server keeps finalized entries under 90% of it (CACHE_MAX_SIZE_BYTES), evicting the least recently used first; local-path does not enforce the volume's size, so this is the limit.
     */
    size?: string;
    /**
     * The cache volume's StorageClass. Default: the cluster's default class.
     */
    storageClassName?: string;
    /**
     * How long an entry nobody saves or restores stays, e.g. 168h (GitHub's 7 days). Default 720h. Whole hours; 0 keeps entries until the size evicts them.
     */
    ttl?: string;
}
export interface ContainerResourcesArgs {
    /**
     * CPU limit. Default: none.
     */
    cpuLimit?: string;
    /**
     * CPU request, e.g. 50m.
     */
    cpuRequest?: string;
    /**
     * Memory limit. Default: none.
     */
    memoryLimit?: string;
    /**
     * Memory request, e.g. 128Mi.
     */
    memoryRequest?: string;
}
export interface ControllerMonitoringArgs {
    /**
     * Create a PrometheusRule alerting on listeners that are not running and jobs queued without a runner. Off unless set; {} creates it. The cluster must already have the Prometheus Operator's CRDs.
     */
    alerts?: inputs.MonitoringAlertsArgs;
    /**
     * Create a Grafana dashboard ConfigMap of the listener metrics. Off unless set; {} creates it.
     */
    dashboard?: inputs.MonitoringDashboardArgs;
    /**
     * Admit only these scrapers, and the GateAgent, to the controller and listener pods' port 8080. Off unless set; without a policy in the namespace the pods are reachable by everything.
     */
    networkPolicy?: inputs.MonitoringNetworkPolicyArgs;
    /**
     * Create a PodMonitor for the controller and listener pods. Off unless set; {} creates it. The cluster must already have the Prometheus Operator's CRDs.
     */
    podMonitor?: inputs.MonitoringPodMonitorArgs;
    /**
     * Put prometheus.io/scrape, port and path annotations on the controller pod, for a scraper that discovers pods by them. The listeners' annotations are each Pool's listenerScrapeAnnotations.
     */
    scrapeAnnotations?: boolean;
}
export interface CratesMirrorArgs {
    /**
     * The nginx image, 1.27.3 or later, pinned by digest. Default: nginx-unprivileged 1.30.8 from GHCR. It must run as UID 101 and listen as nginx's unprivileged build does.
     */
    image?: string;
    /**
     * How long the index's answer for a crate is used before crates.io is asked again, e.g. 1m. Default 1m. Past it the cached answer is still served while nginx refreshes it, so a version published within the TTL can be missing for one more job.
     */
    indexTtl?: string;
    /**
     * The mirror pod's PriorityClass. Default: none. The class must exist.
     */
    priorityClassName?: string;
    /**
     * The cache volume's size. Default 20Gi. nginx keeps the cache under 90% of it, evicting the least recently used crate first. Whether the volume is held to its size is the StorageClass's business: local-path does not enforce it.
     */
    size?: string;
    /**
     * The cache volume's StorageClass. Default: the cluster's default class.
     */
    storageClassName?: string;
    /**
     * How long a crate file nobody downloads stays cached, counted from its last download, e.g. 720h. Default 720h.
     */
    ttl?: string;
}
export interface DeviceOfferArgs {
    count?: number;
    name: string;
    paths: string[];
}
export interface GateAgentImagePullArgs {
    password: pulumi.Input<string>;
    /**
     * Registry host for the image pull credentials. Defaults to git.antimatter-studios.com.
     */
    registry?: pulumi.Input<string | undefined>;
    username: pulumi.Input<string>;
}
export interface GateAgentNetworkPolicyArgs {
    /**
     * Extra sources allowed to reach port 8080, e.g. a metrics scraper: {namespaceLabels: {"kubernetes.io/metadata.name": "monitoring"}}. Runner namespaces not created by a Pool need an entry too.
     */
    allow?: inputs.GateAgentSourceArgs[];
    /**
     * Create the agent's ingress NetworkPolicy. Default true; false lets any pod reach the agent.
     */
    enabled?: boolean;
}
export interface GateAgentProbeArgs {
    /**
     * Run the probe, a DaemonSet on every node. Default false. It logs its slot decisions; it publishes them only with manageSlots.
     */
    enabled?: boolean;
    /**
     * Pressure-triggered eviction of the youngest runner pod: off, dry-run (log only) or on. Default dry-run. on lets the probe delete pods in runnerNamespaces, and only there.
     */
    evict?: string;
    /**
     * How the probe reacts, PROBE_* env: pressure thresholds, rates and interval, e.g. {PROBE_PSI_MEMORY_SOME_HIGH: "15", PROBE_INCREASE_STEP: "1"}. Defaults and meanings: antimatter-vps docs/runner-gate.md. No slot counts: PROBE_FLOOR and PROBE_CEILING are refused, the bounds come from the node. PROBE_SLOTS and PROBE_EVICT come from manageSlots and evict.
     */
    settings?: {
        [key: string]: string;
    };
}
export interface GateAgentSourceArgs {
    /**
     * Labels of the source's namespace. Unset, podLabels select only pods in the agent's own namespace.
     */
    namespaceLabels?: {
        [key: string]: string;
    };
    /**
     * Labels of the source pods. Unset, every pod in the matching namespaces.
     */
    podLabels?: {
        [key: string]: string;
    };
}
export interface GitHubAppArgs {
    appId: pulumi.Input<string>;
    installationId: pulumi.Input<string>;
    privateKey: pulumi.Input<string>;
}
export interface GiteaContainerResourcesArgs {
    cpuLimit?: string;
    cpuRequest?: string;
    memoryLimit?: string;
    memoryRequest?: string;
}
export interface GiteaNetworkPolicyArgs {
    /**
     * Exceptions: pods matching the selectors, on these TCP ports, e.g. an in-cluster Gitea Service's pods.
     */
    allow?: inputs.NetworkAllowArgs[];
    /**
     * Refuse the private ranges (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, 169.254.0.0/16): the LAN, the cluster's pod and service networks, carrier-grade NAT and link-local. Default true. A Gitea instance reached at a private address then needs an allow entry for its pods, or blockPrivate false.
     */
    blockPrivate?: boolean;
}
export interface MetricsSourceArgs {
    /**
     * Labels of the scraper's namespace. Unset, podLabels select only pods in the controller's namespace.
     */
    namespaceLabels?: {
        [key: string]: string;
    };
    /**
     * Labels of the scraper's pods. Unset, every pod in the matching namespaces.
     */
    podLabels?: {
        [key: string]: string;
    };
}
export interface MonitoringAlertsArgs {
    /**
     * Labels on the PrometheusRule, for a Prometheus that selects rules by label.
     */
    labels?: {
        [key: string]: string;
    };
    /**
     * How long a listener must be down or missing before its alert fires. Default 5m.
     */
    listenerFor?: string;
    /**
     * The poolIds expected to have a listener. Each gets an alert for having no listener metrics at all, which covers a listener that never started and a controller that is down.
     */
    poolIds?: string[];
    /**
     * How long jobs must be assigned to a pool without running before the alert fires. Default 10m.
     */
    queuedFor?: string;
}
export interface MonitoringDashboardArgs {
    /**
     * Labels on the ConfigMap, added to grafana_dashboard: "1", which a label of the same name replaces.
     */
    labels?: {
        [key: string]: string;
    };
    /**
     * Existing namespace for the ConfigMap, where Grafana's sidecar looks. Defaults to the controller's namespace.
     */
    namespace?: pulumi.Input<string | undefined>;
}
export interface MonitoringNetworkPolicyArgs {
    /**
     * The scrapers allowed to reach port 8080, at least one, e.g. {namespaceLabels: {"kubernetes.io/metadata.name": "monitoring"}, podLabels: {"app.kubernetes.io/name": "prometheus"}}.
     */
    allow?: inputs.MetricsSourceArgs[];
    /**
     * The GateAgent's namespace: its agent pods read the listeners' metrics, so they are always admitted. Defaults to arc-systems.
     */
    gateAgentNamespace?: pulumi.Input<string | undefined>;
}
export interface MonitoringPodMonitorArgs {
    /**
     * The scrape interval, e.g. 30s. Defaults to Prometheus's own.
     */
    interval?: string;
    /**
     * Labels on the PodMonitor, for a Prometheus that selects monitors by label, e.g. {release: "kps"}.
     */
    labels?: {
        [key: string]: string;
    };
}
export interface NetworkAllowArgs {
    namespaceLabels?: {
        [key: string]: string;
    };
    podLabels?: {
        [key: string]: string;
    };
    ports?: number[];
}
export interface PodResourcesArgs {
    cpuLimit?: string;
    cpuRequest?: string;
    memoryLimit?: string;
    memoryRequest?: string;
}
export interface PoolActionsCacheArgs {
    /**
     * The namespace of the Controller that runs the cache server. Default arc-systems.
     */
    namespace?: string;
}
export interface PoolCratesMirrorArgs {
    /**
     * Ignored. The mirror serves plain HTTP and has no certificate.
     *
     * @deprecated The crates mirror serves plain HTTP and has no CA: remove caCertificate.
     */
    caCertificate?: pulumi.Input<string | undefined>;
    /**
     * The namespace of the Controller that runs the mirror. Default arc-systems.
     */
    namespace?: string;
}
export interface PoolGateClaimArgs {
    /**
     * The GateAgent's namespace: the URL is http://runner-gate-agent.<namespace>.svc:8080, and it is the default for networkPolicy.gateAgentNamespace. Set exactly one of url or agentNamespace.
     */
    agentNamespace?: pulumi.Input<string | undefined>;
    /**
     * The claim endpoint's base URL, set as RUNNER_GATE_URL. Set exactly one of url or agentNamespace. With a networkPolicy, an in-cluster URL also needs the policy to allow it.
     */
    url?: pulumi.Input<string | undefined>;
}
export interface PoolHookArgs {
    /**
     * Environment for the runner container, which the hook sees.
     */
    env?: pulumi.Input<{
        [key: string]: pulumi.Input<string>;
    } | undefined>;
    /**
     * Extra files beside the script in /etc/arc-hooks.
     */
    files?: {
        [key: string]: string;
    };
    /**
     * Fail every job started by a pull request from a fork. Default true.
     */
    rejectForks?: boolean;
    /**
     * A script run after the fork check and the gateClaim, if set; a non-zero exit fails the job.
     */
    script?: string;
}
export interface PoolMaxRunnersAgentArgs {
    /**
     * Let the runner-gate agent own the live maxRunners. Default false. The AutoscalingRunnerSet is marked with the annotation runners.antimatter.studios/max-runners-agent. A new scale set starts at maxRunners (default 1); after that each deploy reads the live spec.maxRunners from the cluster, through the pool's kubernetes provider, and renders that value, so the Helm upgrade leaves the agent's value as it is. A failed read stops the deploy.
     */
    enabled?: boolean;
}
export interface PoolNetworkPolicyArgs {
    allow?: inputs.NetworkAllowArgs[];
    blockPrivate?: boolean;
    /**
     * The GateAgent's namespace: runners may always reach its agent pods on port 8080. Defaults to arc-systems.
     */
    gateAgentNamespace?: pulumi.Input<string | undefined>;
}
export interface PoolRegistryMirrorArgs {
    /**
     * The namespace of the Controller that runs the mirror. Default arc-systems.
     */
    namespace?: string;
    /**
     * Registries to pull through the mirror, by host. Default docker.io, ghcr.io, quay.io. One the mirror does not cache costs nothing but a failed lookup: podman goes to the registry itself.
     */
    upstreams?: string[];
}
export interface PoolSlotsArgs {
    /**
     * Request one runner slot per runner pod. Default false. Only nodes where the GateAgent (manageSlots) has published slots can run the pool's pods; until then they stay Pending and their jobs wait at GitHub.
     */
    enabled?: boolean;
    /**
     * The extended resource that counts a node's runner slots. Default runners.antimatter.studios/slot.
     */
    resourceName?: string;
}
export interface PoolVMArgs {
    /**
     * The node directory holding the published base, mounted read-only at /base: what `local-vm.py publish-base` writes, e.g. /var/lib/fswth/x64/current. Every node that runs the pool needs it.
     */
    basePath: string;
    /**
     * The pod's CPU request, its weight when the node's CPU is contended. Default 250m.
     */
    cpuRequest?: string;
    /**
     * The guest's virtual CPUs. The pod has no CPU limit, as the Linux runners have none; it requests cpuRequest. Default 4.
     */
    cpus?: number;
    /**
     * The launcher image, pinned by digest: fs-windows-test-harness's vm-runner (ghcr.io/antimatter-studios/fswth-vm-runner).
     */
    image: string;
    /**
     * The guest's memory in MiB (its -m). The pod's memory limit is this plus 1024 MiB for QEMU and the launcher, so the guest can use all of it without being killed; the launcher's balloon gives back what the guest does not use. Default 6144.
     */
    memoryMiB?: number;
    /**
     * The pod's memory request: what the scheduler counts, a small share like the Linux runners'. The guest may grow to memoryMiB above it. Default 512Mi.
     */
    memoryRequest?: string;
    /**
     * Seconds a job may run before the launcher gives up on it. Default 21600 (six hours).
     */
    timeout?: number;
}
export interface PrePullArgs {
    /**
     * Images kept on every node, each of which must have `true` on its PATH. Default: the default runner and podman images. List a pool's own image here if it sets one.
     */
    images?: string[];
    /**
     * The pre-pull pods' PriorityClass, e.g. a low one so they are evicted first. Default: none. The class must exist.
     */
    priorityClassName?: string;
}
export interface RegistryMirrorArgs {
    /**
     * The registry image, pinned by digest. Default: distribution 3.1.2 from GHCR.
     */
    image?: string;
    /**
     * The mirror pod's PriorityClass. Default: none. The class must exist.
     */
    priorityClassName?: string;
    /**
     * The cache volume's size, shared by all upstreams. Default 50Gi. Whether it is enforced is the StorageClass's business: local-path does not enforce it.
     */
    size?: string;
    /**
     * The cache volume's StorageClass. Default: the cluster's default class.
     */
    storageClassName?: string;
    /**
     * How long a cached manifest or blob lives, counted from when it was cached (a cache hit does not extend it), e.g. 720h. Default 720h. 0 keeps everything.
     */
    ttl?: string;
    /**
     * Registries to cache, by host. Default docker.io, ghcr.io, quay.io. Anonymous only: private images are not cached, and their pulls go to the upstream with the job's own credentials.
     */
    upstreams?: string[];
}
export interface RunnerGroupArgs {
    allowsPublicRepositories?: boolean;
    name: string;
    visibility?: string;
}
export interface SwapPluginArgs {
    /**
     * The plugin image, pinned by digest: ghcr.io/antimatter-studios/nri-runner-swap:<commit>@sha256:<digest>, which this repository's nri-runner-swap-image workflow publishes from provider/cmd/nri-runner-swap.
     */
    image: string;
    /**
     * Only nodes with these labels run the plugin. Default: every node. Each node needs containerd with NRI enabled (the socket /var/run/nri/nri.sock); on one without it the plugin's pod does not start.
     */
    nodeSelector?: {
        [key: string]: string;
    };
    /**
     * The plugin pods' PriorityClass. Default system-node-critical, so memory pressure, when swap matters, does not evict it first.
     */
    priorityClassName?: string;
}
//# sourceMappingURL=input.d.ts.map