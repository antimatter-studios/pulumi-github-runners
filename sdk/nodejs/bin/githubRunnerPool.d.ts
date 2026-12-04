import * as pulumi from "@pulumi/pulumi";
import * as inputs from "./types/input";
/**
 * One organisation's self-hosted runners on one machine: credentials, runner group, scale set, Docker sidecar and job-started hook.
 */
export declare class GithubRunnerPool extends pulumi.ComponentResource {
    /**
     * Returns true if the given object is an instance of GithubRunnerPool.  This is designed to work even
     * when multiple copies of the Pulumi SDK have been loaded into the same process.
     */
    static isInstance(obj: any): obj is GithubRunnerPool;
    readonly namespace: pulumi.Output<string>;
    readonly scaleSetName: pulumi.Output<string>;
    /**
     * Create a GithubRunnerPool resource with the given unique name, arguments, and options.
     *
     * @param name The _unique_ name of the resource.
     * @param args The arguments to use to populate this resource's properties.
     * @param opts A bag of options that control this resource's behavior.
     */
    constructor(name: string, args: GithubRunnerPoolArgs, opts?: pulumi.ComponentResourceOptions);
}
/**
 * The set of arguments for constructing a GithubRunnerPool resource.
 */
export interface GithubRunnerPoolArgs {
    /**
     * Send the jobs' caches (actions/cache, actions/setup-* caching, anything on @actions/cache) to the Controller's actionsCache, which keeps each repository's caches to itself as GitHub does. The pod patches the runner so ACTIONS_RESULTS_URL can be set, and each job's hook sets the server's URL when it answers; otherwise caches and artifacts go to GitHub. Off unless set. With a networkPolicy, runners may reach the server's pods whether or not this is set.
     */
    actionsCache?: inputs.PoolActionsCacheArgs;
    /**
     * Recommended GitHub App credential for ARC and the optional runner group. Set exactly one of app or token. For runner group management, the App needs organisation Self-hosted runners: write.
     */
    app?: pulumi.Input<inputs.GitHubAppArgs | undefined>;
    /**
     * The containerd blockio class of every container in the runner pod (the runner, its podman sidecar and the containers podman starts inside it), set as the pod annotation blockio.resources.beta.kubernetes.io/pod. The node's containerd turns the class into the containers' cgroup io limits (io.max), e.g. a read-bandwidth cap per disk, from its blockio_config_file. The class must be defined on every node the pool runs on: containerd refuses to create a container whose class it does not know, and also one with any class when blockio is not configured, unless the node sets ignore_blockio_not_enabled_errors. Default: none, and no annotation.
     */
    blockioClass?: string;
    /**
     * The cluster's DNS domain (the kubelet's --cluster-domain), the Controller's clusterDomain. Default cluster.local. The registry mirror, crates mirror and actions cache URLs jobs get name each Service fully, <service>.<namespace>.svc.<clusterDomain>, so they resolve without search domains: runner pods use ndots:1, and musl, unlike glibc, does not fall back to the search domains for a dotted name.
     */
    clusterDomain?: string;
    /**
     * https://github.com/<org>, or a repository URL for repository runners.
     */
    configUrl: string;
    /**
     * The runner container's CPU limit. Defaults to no container CPU limit. A pod-level CPU limit takes precedence.
     */
    cpuLimit?: string;
    cpuRequest?: string;
    /**
     * Fetch crates.io through the Controller's cratesMirror: each job's hook checks the mirror answers, then writes cargo's source replacement into the runner's work directory (/home/runner/_work/.cargo/config.toml), with registry.default = crates-io so cargo publish still goes to crates.io. A mirror that does not answer leaves cargo on crates.io. Off unless set. With a networkPolicy, runners may reach the mirror's pods whether or not this is set, so turning it off does not cut off running jobs.
     */
    cratesMirror?: inputs.PoolCratesMirrorArgs;
    /**
     * Device-plugin resources each runner pod gets, in both the runner and its Docker sidecar (so a pod takes the count twice), e.g. {"devic.es/fuse": "1"}.
     */
    devices?: {
        [key: string]: string;
    };
    /**
     * The Docker sidecar's memory limit. Defaults to none. A pod-level memory limit takes precedence.
     */
    dockerMemoryLimit?: string;
    /**
     * The Docker sidecar's memory request. Default 128Mi. Docker builds and job services run here, so with LimitedSwap this request is also what sizes the sidecar's swap, unless swapPerContainer is set.
     */
    dockerMemoryRequest?: string;
    dockerStorageLimit?: string;
    /**
     * Every job's default environment, which a job can override, e.g. {GOMAXPROCS: "2", CARGO_BUILD_JOBS: "2", FLTH_RESOURCE_PROFILE: "low"}: with no CPU limit, jobs otherwise size their parallelism to the whole node.
     */
    env?: pulumi.Input<{
        [key: string]: string;
    } | undefined>;
    ephemeralStorageLimit?: string;
    ephemeralStorageRequest?: string;
    /**
     * Claim each job's runner-gate reservation through the cluster's gate agent, after the fork check and before hook.script. A gate that cannot be reached lets the job run; an expired reservation fails it. Off unless set.
     */
    gateClaim?: inputs.PoolGateClaimArgs;
    /**
     * What runs before every job's first step.
     */
    hook?: inputs.PoolHookArgs;
    /**
     * The runner image, pinned by digest. Default: the antimatter actions-runner image.
     */
    image?: string;
    /**
     * The PriorityClass of the pool's listener pod, which ARC's controller runs to take the pool's jobs, e.g. a high one so runners cannot starve it. Default: none. The class must exist.
     */
    listenerPriorityClassName?: string;
    /**
     * The listener container's requests and limits. Default: none.
     */
    listenerResources?: inputs.ContainerResourcesArgs;
    /**
     * Put prometheus.io/scrape, port and path annotations on the pool's listener pod, for a scraper that discovers pods by them. Default false. Needs the Controller's listener metrics.
     */
    listenerScrapeAnnotations?: boolean;
    /**
     * Jobs at once. Default 2. With maxRunnersAgent enabled, only where a new scale set starts (default 1, or minRunners if higher), not a ceiling: the agent owns the live value, every deploy keeps the value live in the cluster, and a later change here is not applied.
     */
    maxRunners?: number;
    /**
     * Let the runner-gate agent set the live maxRunners from the cluster's load, with no cap. Off unless enabled. Each deploy then reads the scale set's live maxRunners through the pool's kubernetes provider and keeps it.
     */
    maxRunnersAgent?: inputs.PoolMaxRunnersAgentArgs;
    /**
     * The runner container's memory limit. Defaults to none. A pod-level memory limit takes precedence.
     */
    memoryLimit?: string;
    memoryRequest?: string;
    /**
     * Idle runners kept ready. Default 0.
     */
    minRunners?: number;
    /**
     * Keep runner pods off private addresses.
     */
    networkPolicy?: inputs.PoolNetworkPolicyArgs;
    /**
     * Only nodes with these labels run the pool's runners, e.g. {"kubernetes.io/hostname": "s2"} for one pool per node, so whatever picks the pool's label (the runner gate) picks the node.
     */
    nodeSelector?: {
        [key: string]: string;
    };
    /**
     * One budget the runner and its Docker sidecar share. A pod-level CPU or memory limit replaces the corresponding container limits.
     */
    podResources?: inputs.PodResourcesArgs;
    podmanImage?: string;
    /**
     * A DNS-safe key for the pool; its runners live in namespace arc-runners-<poolId>.
     */
    poolId: string;
    /**
     * The runner pods' PriorityClass, e.g. a low one so the cluster's own services win under pressure and runners are evicted first. The class must exist.
     */
    priorityClassName?: string;
    /**
     * Pull images from the mirrored registries through the Controller's registryMirror, falling back to each registry itself when the mirror cannot answer. Off unless set. With a networkPolicy, runners may reach the mirror's pods whether or not this is set.
     */
    registryMirror?: inputs.PoolRegistryMirrorArgs;
    /**
     * The organisation's runner group the runners join, created with the pool's GitHub App or PAT. Requires an organisation configUrl.
     */
    runnerGroup?: inputs.RunnerGroupArgs;
    /**
     * The runs-on label: <machine>-<os>-<arch>, e.g. ryzen-linux-x64.
     */
    scaleSetName: string;
    /**
     * Take one of the node's runner slots per runner pod, so runners are placed only where the node's load leaves room. Off unless enabled.
     */
    slots?: inputs.PoolSlotsArgs;
    /**
     * Groups the runner pod's processes join.
     */
    supplementalGroups?: number[];
    /**
     * The swap every container of a runner pod gets, a quantity such as 1Gi (0 for none), in place of LimitedSwap's share of its memory request (128Mi of request on 30Gi of RAM and 72Gi of swap is about 305Mi). Set as the pod annotation runners.antimatter.studios/swap-per-container in bytes, which the Controller's swapPlugin applies to each container's cgroup memory.swap.max: the runner, its podman sidecar, and so the containers podman starts below the sidecar's cgroup. Needs the swapPlugin on the nodes; without it, the pods get the kubelet's swap. Default: none, and no annotation.
     */
    swapPerContainer?: string;
    /**
     * Alternative fine-grained PAT for ARC and the optional runner group. Set exactly one of app or token. For ARC, grant Self-hosted runners read and write, and repository Administration read.
     */
    token?: pulumi.Input<string | undefined>;
    /**
     * Images mounted read-only into the runner and its Docker sidecar at /opt/tool-layers/<name>, e.g. {"rust-1.95.0": "ghcr.io/acme/tool-rust@sha256:…"}: a toolchain every job would otherwise download and unpack is read from the node's image store instead (Kubernetes image volumes: the ImageVolume feature gate on every node, containerd 2.1 or later). A name is lower-case letters, digits, '.' and '-'; an image is pinned by digest. Default: none.
     */
    toolLayers?: {
        [key: string]: string;
    };
    /**
     * Spread the pool's runners evenly across nodes, hard. For multi-node clusters.
     */
    topologySpread?: boolean;
    /**
     * Run each job in a throwaway copy of a QEMU guest (Windows on a Linux node) instead of the runner container: the pod becomes a launcher with small CPU and memory requests, a memory limit that holds the whole guest, and no podman sidecar. The fork check and the gate claim run in the guest. Off unless set.
     */
    vm?: inputs.PoolVMArgs;
    workVolumeSize?: string;
}
//# sourceMappingURL=githubRunnerPool.d.ts.map