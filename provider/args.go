package pipelinerunners

import (
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// GateAgentArgs configure one cluster's runner-gate agent.
type GateAgentArgs struct {
	Cluster           pulumi.StringInput      `pulumi:"cluster"`
	Token             pulumi.StringInput      `pulumi:"token" provider:"secret"`
	Image             pulumi.StringInput      `pulumi:"image"`
	GateURL           pulumi.StringPtrInput   `pulumi:"gateUrl,optional"`
	Namespace         pulumi.StringPtrInput   `pulumi:"namespace,optional"`
	ListenerNamespace pulumi.StringPtrInput   `pulumi:"listenerNamespace,optional"`
	RunnerNamespaces  pulumi.StringArrayInput `pulumi:"runnerNamespaces"`
	Interval          *string                 `pulumi:"interval,optional"`
	ImagePull         GateAgentImagePullInput `pulumi:"imagePull"`

	NetworkPolicy *GateAgentNetworkPolicy `pulumi:"networkPolicy,optional"`

	// ManageSlots lets the agent publish each node's runner slots (see PoolSlots). Off by default:
	// the agent starts in dry-run, and the write permission is granted only when it is asked for.
	ManageSlots *bool `pulumi:"manageSlots,optional"`
	// ManageMaxRunners lets the agent set each pool's live maxRunners (see PoolMaxRunnersAgent). Off
	// by default, for the same reason.
	ManageMaxRunners *bool `pulumi:"manageMaxRunners,optional"`
	// MaxRunnersMode is the agent's live maxRunners: off, dry-run or apply (AGENT_MAX_RUNNERS).
	MaxRunnersMode *string `pulumi:"maxRunnersMode,optional"`
	// MaxRunnersSettings are the agent's other AGENT_MAX_RUNNERS_* settings.
	MaxRunnersSettings map[string]string `pulumi:"maxRunnersSettings,optional"`
	// Probe is the per-node runner-gate probe (#23, #31).
	Probe *GateAgentProbe `pulumi:"probe,optional"`
}

// GateAgentProbe runs runner-gate probe on every node: AIMD runner slots from pressure, and eviction
// of the youngest runner pod when memory runs out.
type GateAgentProbe struct {
	Enabled  *bool             `pulumi:"enabled,optional"`
	Evict    *string           `pulumi:"evict,optional"`
	Settings map[string]string `pulumi:"settings,optional"`
}

func (p *GateAgentProbe) Annotate(an infer.Annotator) {
	an.Describe(&p.Enabled, "Run the probe, a DaemonSet on every node. Default false. It logs its slot decisions; it publishes them only with manageSlots.")
	an.Describe(&p.Evict, "Pressure-triggered eviction of the youngest runner pod: off, dry-run (log only) or on. Default dry-run. on lets the probe delete pods in runnerNamespaces, and only there.")
	an.Describe(&p.Settings, "How the probe reacts, PROBE_* env: pressure thresholds, rates and interval, e.g. {PROBE_PSI_MEMORY_SOME_HIGH: \"15\", PROBE_INCREASE_STEP: \"1\"}. Defaults and meanings: antimatter-vps docs/runner-gate.md. No slot counts: PROBE_FLOOR and PROBE_CEILING are refused, the bounds come from the node. PROBE_SLOTS and PROBE_EVICT come from manageSlots and evict.")
}

// GateAgentNetworkPolicy guards the agent's port: runner namespaces, plus the sources listed here.
type GateAgentNetworkPolicy struct {
	Enabled *bool             `pulumi:"enabled,optional"`
	Allow   []GateAgentSource `pulumi:"allow,optional"`
}

// GateAgentSource is one extra source: pods matching the selectors.
type GateAgentSource struct {
	NamespaceLabels map[string]string `pulumi:"namespaceLabels,optional"`
	PodLabels       map[string]string `pulumi:"podLabels,optional"`
}

func (a *GateAgentArgs) Annotate(an infer.Annotator) {
	an.Describe(&a.Cluster, "The cluster name registered with the public runner-gate, e.g. homelab.")
	an.Describe(&a.Token, "The public runner-gate's agent token for this cluster.")
	an.Describe(&a.Image, "The agent image, pinned to a 16-hex tag: "+gateAgentImageRepository+":<tag>.")
	an.Describe(&a.GateURL, "The public runner-gate URL. Defaults to "+defaultGateAgentURL+".")
	an.Describe(&a.Namespace, "Existing namespace in which to deploy the agent. Defaults to "+defaultGateAgentNamespace+".")
	an.Describe(&a.ListenerNamespace, "Existing namespace of the ARC listener pods. Defaults to "+defaultGateAgentNamespace+".")
	an.Describe(&a.RunnerNamespaces, "Existing runner namespaces in which the agent can list pods, pod metrics and ephemeral runners.")
	an.Describe(&a.Interval, "How often to push a pool snapshot, e.g. 10s. Defaults to the agent's interval.")
	an.Describe(&a.ImagePull, "Registry credentials for the agent image's pull Secret.")
	an.Describe(&a.ManageSlots, "Let the probe publish each node's runner slots (the extended resource "+defaultSlotResource+") for pools with slots enabled: PROBE_SLOTS=apply and patch on nodes/status for the probe. Needs probe.enabled. Default false (dry run); nothing broader than nodes/status patch is granted.")
	an.Describe(&a.MaxRunnersMode, "The agent's live maxRunners: off, dry-run (log the changes) or apply (needs manageMaxRunners). Default apply with manageMaxRunners, else off.")
	an.Describe(&a.MaxRunnersSettings, "How the agent's live maxRunners reacts: AGENT_MAX_RUNNERS_STEP (the most one change raises a pool, default 1) and AGENT_MAX_RUNNERS_INTERVAL (the least time between two changes of a pool, default 1m). No counts or caps.")
	an.Describe(&a.Probe, "The per-node probe (runner-gate probe): AIMD slots and youngest-runner eviction. Off unless enabled.")
	an.Describe(&a.ManageMaxRunners, "Let the agent read and patch the AutoscalingRunnerSets in runnerNamespaces, so it can set each pool's live maxRunners (spec.maxRunners only, by its own code). Default false; granted in runnerNamespaces only.")
	an.Describe(&a.NetworkPolicy, "Who may reach the agent's port 8080. By default only pods in namespaces labelled "+poolNamespaceLabel+", which every Pool's namespace is.")
}

func (p *GateAgentNetworkPolicy) Annotate(an infer.Annotator) {
	an.Describe(&p.Enabled, "Create the agent's ingress NetworkPolicy. Default true; false lets any pod reach the agent.")
	an.Describe(&p.Allow, "Extra sources allowed to reach port 8080, e.g. a metrics scraper: {namespaceLabels: {\"kubernetes.io/metadata.name\": \"monitoring\"}}. Runner namespaces not created by a Pool need an entry too.")
}

func (s *GateAgentSource) Annotate(an infer.Annotator) {
	an.Describe(&s.NamespaceLabels, "Labels of the source's namespace. Unset, podLabels select only pods in the agent's own namespace.")
	an.Describe(&s.PodLabels, "Labels of the source pods. Unset, every pod in the matching namespaces.")
}

func (a *GateAgentImagePull) Annotate(an infer.Annotator) {
	an.Describe(&a.Registry, "Registry host for the image pull credentials. Defaults to "+defaultGateAgentRegistry+".")
}

// PoolArgs are a Pool's inputs: one organisation's runners on one machine.
type PoolArgs struct {
	// Not `id`: Pulumi reserves that property name on every resource and strips it from a
	// component's inputs, so a pool declared with `id` arrived with an empty one.
	ID           string `pulumi:"poolId"`
	ConfigURL    string `pulumi:"configUrl"`
	ScaleSetName string `pulumi:"scaleSetName"`

	// A pointer to the interface: Pulumi's schema wants an optional object behind a pointer, and the
	// interface is what takes the whole object as one Output.
	App   *GitHubAppInput    `pulumi:"app,optional"`
	Token pulumi.StringInput `pulumi:"token,optional" provider:"secret"`

	RunnerGroup *RunnerGroup `pulumi:"runnerGroup,optional"`

	MinRunners *int    `pulumi:"minRunners,optional"`
	MaxRunners *int    `pulumi:"maxRunners,optional"`
	Image      *string `pulumi:"image,optional"`

	PodmanImage    *string             `pulumi:"podmanImage,optional"`
	RegistryMirror *PoolRegistryMirror `pulumi:"registryMirror,optional"`
	CratesMirror   *PoolCratesMirror   `pulumi:"cratesMirror,optional"`
	ActionsCache   *PoolActionsCache   `pulumi:"actionsCache,optional"`
	ClusterDomain  *string             `pulumi:"clusterDomain,optional"`

	CPURequest              *string       `pulumi:"cpuRequest,optional"`
	CPULimit                *string       `pulumi:"cpuLimit,optional"`
	MemoryRequest           *string       `pulumi:"memoryRequest,optional"`
	MemoryLimit             *string       `pulumi:"memoryLimit,optional"`
	EphemeralStorageRequest *string       `pulumi:"ephemeralStorageRequest,optional"`
	EphemeralStorageLimit   *string       `pulumi:"ephemeralStorageLimit,optional"`
	WorkVolumeSize          *string       `pulumi:"workVolumeSize,optional"`
	DockerMemoryRequest     *string       `pulumi:"dockerMemoryRequest,optional"`
	DockerMemoryLimit       *string       `pulumi:"dockerMemoryLimit,optional"`
	DockerStorageLimit      *string       `pulumi:"dockerStorageLimit,optional"`
	PodResources            *PodResources `pulumi:"podResources,optional"`

	TopologySpread     *bool             `pulumi:"topologySpread,optional"`
	NodeSelector       map[string]string `pulumi:"nodeSelector,optional"`
	PriorityClassName  *string           `pulumi:"priorityClassName,optional"`
	BlockioClass       *string           `pulumi:"blockioClass,optional"`
	SwapPerContainer   *string           `pulumi:"swapPerContainer,optional"`
	Devices            map[string]string `pulumi:"devices,optional"`
	SupplementalGroups []int             `pulumi:"supplementalGroups,optional"`
	ToolLayers         map[string]string `pulumi:"toolLayers,optional"`

	// Env is every job's default environment, which a job can override. Its use is telling jobs how
	// much of the machine to assume: with no CPU limit, nproc and every tool's default parallelism
	// see the whole node, so two jobs each sized to all of it overload the node.
	Env           pulumi.StringMapInput `pulumi:"env,optional"`
	Hook          *PoolHook             `pulumi:"hook,optional"`
	NetworkPolicy *PoolNetworkPolicy    `pulumi:"networkPolicy,optional"`
	Slots         *PoolSlots            `pulumi:"slots,optional"`

	ListenerPriorityClassName *string              `pulumi:"listenerPriorityClassName,optional"`
	ListenerResources         *ContainerResources  `pulumi:"listenerResources,optional"`
	GateClaim                 *PoolGateClaim       `pulumi:"gateClaim,optional"`
	ListenerScrapeAnnotations *bool                `pulumi:"listenerScrapeAnnotations,optional"`
	MaxRunnersAgent           *PoolMaxRunnersAgent `pulumi:"maxRunnersAgent,optional"`

	VM *PoolVM `pulumi:"vm,optional"`
}

// PoolGateClaim has every job claim its runner-gate reservation before its first step. Exactly one
// field is set.
type PoolGateClaim struct {
	URL            pulumi.StringPtrInput `pulumi:"url,optional"`
	AgentNamespace pulumi.StringPtrInput `pulumi:"agentNamespace,optional"`
}

// PoolMaxRunnersAgent hands the pool's live maxRunners to the runner-gate agent (#25), which grows
// and shrinks it with the machines' load. maxRunners becomes only where a new scale set starts: every
// deploy reads the scale set's live maxRunners and renders that value, so the Helm upgrade writes
// back what is already there and never undoes the agent. Nothing here caps the agent.
type PoolMaxRunnersAgent struct {
	Enabled *bool `pulumi:"enabled,optional"`
}

// PoolSlots makes each runner pod take one of its node's runner slots, an extended resource the
// GateAgent publishes per node from the node's measured load (#24). The scheduler then places a
// runner only where there is room, and a pod with no slot stays Pending while its job waits at
// GitHub, where waiting costs nothing.
type PoolSlots struct {
	Enabled      *bool   `pulumi:"enabled,optional"`
	ResourceName *string `pulumi:"resourceName,optional"`
}

// RunnerGroup is the organisation's runner group the pool's runners join, created with the pool's credential.
type RunnerGroup struct {
	Name                     string  `pulumi:"name"`
	Visibility               *string `pulumi:"visibility,optional"`
	AllowsPublicRepositories *bool   `pulumi:"allowsPublicRepositories,optional"`
}

// PodResources is one budget for the whole runner pod (pod-level resources, Kubernetes 1.34+).
type PodResources struct {
	CPULimit      *string `pulumi:"cpuLimit,optional"`
	MemoryLimit   *string `pulumi:"memoryLimit,optional"`
	CPURequest    *string `pulumi:"cpuRequest,optional"`
	MemoryRequest *string `pulumi:"memoryRequest,optional"`
}

// PoolHook is what runs before every job's first step.
type PoolHook struct {
	RejectForks *bool                 `pulumi:"rejectForks,optional"`
	Script      *string               `pulumi:"script,optional"`
	Files       map[string]string     `pulumi:"files,optional"`
	Env         pulumi.StringMapInput `pulumi:"env,optional"`
}

// PoolNetworkPolicy keeps runner pods off private addresses, except where allowed.
type PoolNetworkPolicy struct {
	BlockPrivate       *bool                 `pulumi:"blockPrivate,optional"`
	Allow              []NetworkAllow        `pulumi:"allow,optional"`
	GateAgentNamespace pulumi.StringPtrInput `pulumi:"gateAgentNamespace,optional"`
}

// NetworkAllow is one exception: pods matching the selectors, on these TCP ports.
type NetworkAllow struct {
	NamespaceLabels map[string]string `pulumi:"namespaceLabels,optional"`
	PodLabels       map[string]string `pulumi:"podLabels,optional"`
	Ports           []int             `pulumi:"ports,optional"`
}

func (a *PoolArgs) Annotate(an infer.Annotator) {
	an.Describe(&a.ID, "A DNS-safe key for the pool; its runners live in namespace arc-runners-<poolId>.")
	an.Describe(&a.ConfigURL, "https://github.com/<org>, or a repository URL for repository runners.")
	an.Describe(&a.ScaleSetName, "The runs-on label: <machine>-<os>-<arch>, e.g. ryzen-linux-x64.")
	an.Describe(&a.App, "Recommended GitHub App credential for ARC and the optional runner group. Set exactly one of app or token. For runner group management, the App needs organisation Self-hosted runners: write.")
	an.Describe(&a.Token, "Alternative fine-grained PAT for ARC and the optional runner group. Set exactly one of app or token. For ARC, grant Self-hosted runners read and write, and repository Administration read.")
	an.Describe(&a.RunnerGroup, "The organisation's runner group the runners join, created with the pool's GitHub App or PAT. Requires an organisation configUrl.")
	an.Describe(&a.MinRunners, "Idle runners kept ready. Default 0.")
	an.Describe(&a.MaxRunners, "Jobs at once. Default 2. With maxRunnersAgent enabled, only where a new scale set starts (default 1, or minRunners if higher), not a ceiling: the agent owns the live value, every deploy keeps the value live in the cluster, and a later change here is not applied.")
	an.Describe(&a.Image, "The runner image, pinned by digest. Default: the antimatter actions-runner image.")
	an.Describe(&a.RegistryMirror, "Pull images from the mirrored registries through the Controller's registryMirror, falling back to each registry itself when the mirror cannot answer. Off unless set. With a networkPolicy, runners may reach the mirror's pods whether or not this is set.")
	an.Describe(&a.CratesMirror, "Fetch crates.io through the Controller's cratesMirror: each job's hook checks the mirror answers, then writes cargo's source replacement into the runner's work directory (/home/runner/_work/.cargo/config.toml), with registry.default = crates-io so cargo publish still goes to crates.io. A mirror that does not answer leaves cargo on crates.io. Off unless set. With a networkPolicy, runners may reach the mirror's pods whether or not this is set, so turning it off does not cut off running jobs.")
	an.Describe(&a.ActionsCache, "Send the jobs' caches (actions/cache, actions/setup-* caching, anything on @actions/cache) to the Controller's actionsCache, which keeps each repository's caches to itself as GitHub does. The pod patches the runner so ACTIONS_RESULTS_URL can be set, and each job's hook sets the server's URL when it answers; otherwise caches and artifacts go to GitHub. Off unless set. With a networkPolicy, runners may reach the server's pods whether or not this is set.")
	an.Describe(&a.ClusterDomain, "The cluster's DNS domain (the kubelet's --cluster-domain), the Controller's clusterDomain. Default "+defaultClusterDomain+". The registry mirror, crates mirror and actions cache URLs jobs get name each Service fully, <service>.<namespace>.svc.<clusterDomain>, so they resolve without search domains: runner pods use ndots:1, and musl, unlike glibc, does not fall back to the search domains for a dotted name.")
	an.Describe(&a.CPULimit, "The runner container's CPU limit. Defaults to no container CPU limit. A pod-level CPU limit takes precedence.")
	an.Describe(&a.MemoryLimit, "The runner container's memory limit. Defaults to none. A pod-level memory limit takes precedence.")
	an.Describe(&a.DockerMemoryRequest, "The Docker sidecar's memory request. Default 128Mi. Docker builds and job services run here, so with LimitedSwap this request is also what sizes the sidecar's swap, unless swapPerContainer is set.")
	an.Describe(&a.DockerMemoryLimit, "The Docker sidecar's memory limit. Defaults to none. A pod-level memory limit takes precedence.")
	an.Describe(&a.PodResources, "One budget the runner and its Docker sidecar share. A pod-level CPU or memory limit replaces the corresponding container limits.")
	an.Describe(&a.PriorityClassName, "The runner pods' PriorityClass, e.g. a low one so the cluster's own services win under pressure and runners are evicted first. The class must exist.")
	an.Describe(&a.BlockioClass, "The containerd blockio class of every container in the runner pod (the runner, its podman sidecar and the containers podman starts inside it), set as the pod annotation "+blockioPodAnnotation+". The node's containerd turns the class into the containers' cgroup io limits (io.max), e.g. a read-bandwidth cap per disk, from its blockio_config_file. The class must be defined on every node the pool runs on: containerd refuses to create a container whose class it does not know, and also one with any class when blockio is not configured, unless the node sets ignore_blockio_not_enabled_errors. Default: none, and no annotation.")
	an.Describe(&a.SwapPerContainer, "The swap every container of a runner pod gets, a quantity such as 1Gi (0 for none), in place of LimitedSwap's share of its memory request (128Mi of request on 30Gi of RAM and 72Gi of swap is about 305Mi). Set as the pod annotation "+swapPodAnnotation+" in bytes, which the Controller's swapPlugin applies to each container's cgroup memory.swap.max: the runner, its podman sidecar, and so the containers podman starts below the sidecar's cgroup. Needs the swapPlugin on the nodes; without it, the pods get the kubelet's swap. Default: none, and no annotation.")
	an.Describe(&a.TopologySpread, "Spread the pool's runners evenly across nodes, hard. For multi-node clusters.")
	an.Describe(&a.NodeSelector, "Only nodes with these labels run the pool's runners, e.g. {\"kubernetes.io/hostname\": \"s2\"} for one pool per node, so whatever picks the pool's label (the runner gate) picks the node.")
	an.Describe(&a.Devices, "Device-plugin resources each runner pod gets, in both the runner and its Docker sidecar (so a pod takes the count twice), e.g. {\"devic.es/fuse\": \"1\"}.")
	an.Describe(&a.SupplementalGroups, "Groups the runner pod's processes join.")
	an.Describe(&a.ToolLayers, "Images mounted read-only into the runner and its Docker sidecar at "+toolLayersDir+"/<name>, e.g. {\"rust-1.95.0\": \"ghcr.io/acme/tool-rust@sha256:…\"}: a toolchain every job would otherwise download and unpack is read from the node's image store instead (Kubernetes image volumes: the ImageVolume feature gate on every node, containerd 2.1 or later). A name is lower-case letters, digits, '.' and '-'; an image is pinned by digest. Default: none.")
	an.Describe(&a.Env, "Every job's default environment, which a job can override, e.g. {GOMAXPROCS: \"2\", CARGO_BUILD_JOBS: \"2\", FLTH_RESOURCE_PROFILE: \"low\"}: with no CPU limit, jobs otherwise size their parallelism to the whole node.")
	an.Describe(&a.Hook, "What runs before every job's first step.")
	an.Describe(&a.NetworkPolicy, "Keep runner pods off private addresses.")
	an.Describe(&a.ListenerScrapeAnnotations, "Put prometheus.io/scrape, port and path annotations on the pool's listener pod, for a scraper that discovers pods by them. Default false. Needs the Controller's listener metrics.")
	an.Describe(&a.MaxRunnersAgent, "Let the runner-gate agent set the live maxRunners from the cluster's load, with no cap. Off unless enabled. Each deploy then reads the scale set's live maxRunners through the pool's kubernetes provider and keeps it.")
	an.Describe(&a.Slots, "Take one of the node's runner slots per runner pod, so runners are placed only where the node's load leaves room. Off unless enabled.")
	an.Describe(&a.ListenerPriorityClassName, "The PriorityClass of the pool's listener pod, which ARC's controller runs to take the pool's jobs, e.g. a high one so runners cannot starve it. Default: none. The class must exist.")
	an.Describe(&a.ListenerResources, "The listener container's requests and limits. Default: none.")
	an.Describe(&a.VM, "Run each job in a throwaway copy of a QEMU guest (Windows on a Linux node) instead of the runner container: the pod becomes a launcher with small CPU and memory requests, a memory limit that holds the whole guest, and no podman sidecar. The fork check and the gate claim run in the guest. Off unless set.")
	an.Describe(&a.GateClaim, "Claim each job's runner-gate reservation through the cluster's gate agent, after the fork check and before hook.script. A gate that cannot be reached lets the job run; an expired reservation fails it. Off unless set.")
}

func (c *PoolGateClaim) Annotate(an infer.Annotator) {
	an.Describe(&c.URL, "The claim endpoint's base URL, set as RUNNER_GATE_URL. Set exactly one of url or agentNamespace. With a networkPolicy, an in-cluster URL also needs the policy to allow it.")
	an.Describe(&c.AgentNamespace, "The GateAgent's namespace: the URL is http://runner-gate-agent.<namespace>.svc:8080, and it is the default for networkPolicy.gateAgentNamespace. Set exactly one of url or agentNamespace.")
}

func (s *PoolSlots) Annotate(an infer.Annotator) {
	an.Describe(&s.Enabled, "Request one runner slot per runner pod. Default false. Only nodes where the GateAgent (manageSlots) has published slots can run the pool's pods; until then they stay Pending and their jobs wait at GitHub.")
	an.Describe(&s.ResourceName, "The extended resource that counts a node's runner slots. Default "+defaultSlotResource+".")
}

func (m *PoolMaxRunnersAgent) Annotate(an infer.Annotator) {
	an.Describe(&m.Enabled, "Let the runner-gate agent own the live maxRunners. Default false. The AutoscalingRunnerSet is marked with the annotation "+maxRunnersAgentAnnotation+". A new scale set starts at maxRunners (default 1); after that each deploy reads the live spec.maxRunners from the cluster, through the pool's kubernetes provider, and renders that value, so the Helm upgrade leaves the agent's value as it is. A failed read stops the deploy.")
}

func (p *PoolNetworkPolicy) Annotate(an infer.Annotator) {
	an.Describe(&p.GateAgentNamespace, "The GateAgent's namespace: runners may always reach its agent pods on port 8080. Defaults to "+defaultGateAgentNamespace+".")
}

func (h *PoolHook) Annotate(an infer.Annotator) {
	an.Describe(&h.RejectForks, "Fail every job started by a pull request from a fork. Default true.")
	an.Describe(&h.Script, "A script run after the fork check and the gateClaim, if set; a non-zero exit fails the job.")
	an.Describe(&h.Files, "Extra files beside the script in /etc/arc-hooks.")
	an.Describe(&h.Env, "Environment for the runner container, which the hook sees.")
}
