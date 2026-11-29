import * as pulumi from "@pulumi/pulumi";
import * as inputs from "./types/input";
/**
 * Actions Runner Controller for one cluster, and the device plugins its runner pods use.
 */
export declare class GithubRunnerController extends pulumi.ComponentResource {
    /**
     * Returns true if the given object is an instance of GithubRunnerController.  This is designed to work even
     * when multiple copies of the Pulumi SDK have been loaded into the same process.
     */
    static isInstance(obj: any): obj is GithubRunnerController;
    readonly namespace: pulumi.Output<string>;
    /**
     * Create a GithubRunnerController resource with the given unique name, arguments, and options.
     *
     * @param name The _unique_ name of the resource.
     * @param args The arguments to use to populate this resource's properties.
     * @param opts A bag of options that control this resource's behavior.
     */
    constructor(name: string, args?: GithubRunnerControllerArgs, opts?: pulumi.ComponentResourceOptions);
}
/**
 * The set of arguments for constructing a GithubRunnerController resource.
 */
export interface GithubRunnerControllerArgs {
    /**
     * A GitHub Actions cache server (falcondev-oss/github-actions-cache-server) in the controller's namespace, as the Service actions-cache:80, for pools with actionsCache set: caches stay in the cluster, shared across a repository's workflows and runs, per repository and branch as on GitHub. Off unless set.
     */
    actionsCache?: inputs.ActionsCacheArgs;
    /**
     * The cluster's DNS domain (the kubelet's --cluster-domain). Default cluster.local. The crates mirror's config.json and the actions cache's own URLs use the Services' fully qualified names, <service>.<namespace>.svc.<clusterDomain>, which resolve without search domains; each Pool's clusterDomain must match.
     */
    clusterDomain?: string;
    /**
     * A pull-through cache for crates.io (index.crates.io and static.crates.io) in the controller's namespace, as the plain-HTTP Service crates-mirror:80, for pools with cratesMirror set. Off unless set.
     */
    cratesMirror?: inputs.CratesMirrorArgs;
    /**
     * Create the namespace. Default true. False uses an existing namespace as it is: it must exist. Setting false on a Controller that created its namespace deletes that namespace and everything in it.
     */
    createNamespace?: boolean;
    devicePluginImage?: string;
    /**
     * Host devices offered to runner pods, e.g. {name: fuse, paths: [/dev/fuse]} as devic.es/fuse.
     */
    devices?: inputs.DeviceOfferArgs[];
    /**
     * Serve the listeners' metrics on :8080/metrics, which the runner-gate reads. Default true.
     */
    listenerMetrics?: boolean;
    /**
     * Scraping, alerts, a dashboard and a metrics NetworkPolicy. Off unless set; setting it also serves the controller's own metrics on :8080/metrics.
     */
    monitoring?: inputs.ControllerMonitoringArgs;
    /**
     * Where the controller runs. Default arc-systems.
     */
    namespace?: string;
    /**
     * Keep runner images on every node with a DaemonSet, so pods scaled from zero do not wait for them to pull. Off unless set; {} pre-pulls the default runner and podman images.
     */
    prePull?: inputs.PrePullArgs;
    /**
     * The controller manager pod's PriorityClass, e.g. a high one so runners cannot starve it. Default: none. The class must exist. The listeners' is each Pool's listenerPriorityClassName.
     */
    priorityClassName?: string;
    /**
     * A pull-through cache for public registries (default docker.io, ghcr.io, quay.io) in the controller's namespace, as Services registry-mirror-<host>:5000, for pools with registryMirror set. Off unless set. Every runner pod starts with empty image storage, and Docker Hub allows 100 anonymous pulls an hour per IPv4 address, which a machine's runners share.
     */
    registryMirror?: inputs.RegistryMirrorArgs;
    /**
     * The controller manager container's requests and limits. Set, it replaces the default block whole (requests 100m CPU and 128Mi, limits 500m and 512Mi), so a limit left out is no limit.
     */
    resources?: inputs.ContainerResourcesArgs;
    /**
     * A containerd NRI plugin on every node, as the DaemonSet nri-runner-swap in the controller's namespace, that gives every container of a pool with swapPerContainer exactly that much swap (cgroup memory.swap.max), in place of LimitedSwap's share of its memory request. Containers of other pods keep the kubelet's swap. Off unless set. Needs containerd with NRI enabled, which it is by default from containerd 2.0 (k3s 1.33+); the plugin connects to its socket and needs no containerd restart. A node where the plugin is not running starts containers with the kubelet's swap.
     */
    swapPlugin?: inputs.SwapPluginArgs;
    /**
     * The ARC chart version. Default 0.15.1.
     */
    version?: string;
}
//# sourceMappingURL=githubRunnerController.d.ts.map