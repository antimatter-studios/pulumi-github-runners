package pipelinerunners

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// The actions cache is GitHub's cache service in the cluster: actions/cache, the actions/setup-*
// caches and anything else built on @actions/cache save and restore through it instead of GitHub's
// service over the internet, at LAN speed and without GitHub's 10 GB a repository.
//
// The server is falcondev-oss/github-actions-cache-server, which speaks the cache's v2 Twirp API
// (the only one GitHub still serves) and forwards everything else on the results service, such as
// artifacts, to GitHub. It verifies every request's runtime token, a JWT GitHub signs for each job,
// against token.actions.githubusercontent.com's keys, and keys every entry by the token's
// repository_id and its cache scopes (the ac claim: the job's ref, and the refs it may read). So a
// job restores only its own repository's caches, on the branches GitHub would let it read, and saves
// only to its own branch, as on GitHub's service (src/scope.rs).
//
// The runner gives every action ACTIONS_RESULTS_URL from the job message, after the job's own
// environment (NodeScriptActionHandler.cs, ContainerActionHandler.cs), so nothing a job or the pod
// sets reaches an action. The pod's start therefore patches the runner, as the server's
// documentation says: the UTF-16 name ACTIONS_RESULTS_URL in Runner.Worker.dll becomes
// ACTIONS_RESULTS_ORL, so the runner sets a name nobody reads, and an action sees the value from the
// environment. That is GitHub's own URL from the pod, unless the job-started hook found the server
// answering, in which case the hook sets the server's URL for the job through GITHUB_ENV, which hooks
// may write (JobHookProvider.cs processes the hook's file commands). A server that is down costs a
// job nothing: its caches and artifacts go to GitHub as without the cache.

// DefaultActionsCacheImage is the cache server, pinned by digest. 10.0.2 fixes new uploads
// overwriting a live entry's data (#321).
const DefaultActionsCacheImage = "ghcr.io/falcondev-oss/github-actions-cache-server:10.0.2@sha256:177adabc4586adab0ab65cbb889bd87483bd3c6b4cb5209e4c52990405a865fd"

// githubResultsURL is GitHub's results service for github.com, which the runner would set: every
// action's ACTIONS_RESULTS_URL in a patched runner unless the hook sets the cache's.
const githubResultsURL = "https://results-receiver.actions.githubusercontent.com/"

const (
	actionsCacheName = "actions-cache"
	actionsCachePort = 3000
	// As the registry mirror: 30 days since an entry was last saved or restored, on 50Gi. GitHub's
	// own service keeps an unused entry 7 days, but a self-hosted cache costs nothing per day, and a
	// repository built weekly or less still restores its caches.
	defaultActionsCacheTTL  = "720h"
	defaultActionsCacheSize = "50Gi"
	actionsCacheDataDir     = "/app/.data"
	actionsCacheHookFile    = "actions-cache.sh"
	actionsCacheUID         = 65532
	runnerWorkerDLL         = "/home/runner/bin/Runner.Worker.dll"
)

// ActionsCache is the cluster's GitHub Actions cache server.
type ActionsCache struct {
	Size              *string `pulumi:"size,optional"`
	TTL               *string `pulumi:"ttl,optional"`
	Image             *string `pulumi:"image,optional"`
	StorageClassName  *string `pulumi:"storageClassName,optional"`
	PriorityClassName *string `pulumi:"priorityClassName,optional"`
}

func (c *ActionsCache) Annotate(an infer.Annotator) {
	an.Describe(&c.Size, "The cache volume's size. Default "+defaultActionsCacheSize+". The server keeps finalized entries under 90% of it (CACHE_MAX_SIZE_BYTES), evicting the least recently used first; local-path does not enforce the volume's size, so this is the limit.")
	an.Describe(&c.TTL, "How long an entry nobody saves or restores stays, e.g. 168h (GitHub's 7 days). Default "+defaultActionsCacheTTL+". Whole hours; 0 keeps entries until the size evicts them.")
	an.Describe(&c.Image, "The cache server image (falcondev-oss/github-actions-cache-server 10 or later), pinned by digest. Default: 10.0.2.")
	an.Describe(&c.StorageClassName, "The cache volume's StorageClass. Default: the cluster's default class.")
	an.Describe(&c.PriorityClassName, "The cache server pod's PriorityClass. Default: none. The class must exist.")
}

// PoolActionsCache sends the pool's jobs' caches to a Controller's actionsCache.
type PoolActionsCache struct {
	Namespace *string `pulumi:"namespace,optional"`
}

func (c *PoolActionsCache) Annotate(an infer.Annotator) {
	an.Describe(&c.Namespace, "The namespace of the Controller that runs the cache server. Default arc-systems.")
}

func poolActionsCacheNamespace(c PoolActionsCache) string {
	return orDefault(c.Namespace, "arc-systems")
}

// actionsCacheURL is the server's base URL as runners and the server's own upload URLs use it, with
// the Service's fully qualified name (see clusterdomain.go). The trailing slash matters:
// @actions/cache appends its Twirp paths to it.
func actionsCacheURL(namespace, clusterDomain string) string {
	return "http://" + serviceFQDN(actionsCacheName, namespace, clusterDomain) + "/"
}

type actionsCacheSettings struct {
	maxSizeBytes int64
	ttlDays      string
}

func checkActionsCache(c ActionsCache) (actionsCacheSettings, error) {
	var s actionsCacheSettings
	size := orDefault(c.Size, defaultActionsCacheSize)
	bytes, err := quantityBytes(size)
	if err != nil {
		return s, fmt.Errorf("actionsCache.size %q: %w", size, err)
	}
	if bytes < 1<<30 {
		return s, fmt.Errorf("actionsCache.size %q must be at least 1Gi", size)
	}
	s.maxSizeBytes = bytes / 10 * 9
	ttl := orDefault(c.TTL, defaultActionsCacheTTL)
	d, err := time.ParseDuration(ttl)
	if err != nil || d < 0 || d%time.Hour != 0 {
		return s, fmt.Errorf("actionsCache.ttl %q must be whole hours, such as 720h, or 0 to keep entries until evicted", ttl)
	}
	// The server counts its retention in days, fractions allowed; 0 turns it off.
	s.ttlDays = strconv.FormatFloat(d.Hours()/24, 'f', -1, 64)
	return s, nil
}

// actionsCacheEnv is the server's configuration. Defaults the plugin relies on are written out:
// token validation on (it is what keeps one repository out of another's caches), filesystem storage
// and SQLite on the volume, direct downloads off.
func actionsCacheEnv(namespace, clusterDomain string, s actionsCacheSettings) map[string]string {
	return map[string]string{
		"API_BASE_URL":                  strings.TrimSuffix(actionsCacheURL(namespace, clusterDomain), "/"),
		"PORT":                          strconv.Itoa(actionsCachePort),
		"STORAGE_DRIVER":                "filesystem",
		"STORAGE_FILESYSTEM_PATH":       actionsCacheDataDir + "/storage/filesystem",
		"DB_DRIVER":                     "sqlite",
		"DB_SQLITE_PATH":                actionsCacheDataDir + "/sqlite.db",
		"CACHE_MAX_SIZE_BYTES":          strconv.FormatInt(s.maxSizeBytes, 10),
		"CACHE_CLEANUP_OLDER_THAN_DAYS": s.ttlDays,
		"SKIP_TOKEN_VALIDATION":         "false",
		"ENABLE_DIRECT_DOWNLOADS":       "false",
		"DEFAULT_ACTIONS_RESULTS_URL":   strings.TrimSuffix(githubResultsURL, "/"),
	}
}

// actionsCacheHook is the job-started step that sends the job's caches to the server, when it
// answers. It never fails the job. As the crates mirror's hook, it first resolves the server's name
// with a trailing dot, without search domains, as an action in a musl container job resolves it.
func actionsCacheHook(namespace, clusterDomain string) string {
	return `#!/bin/bash
# Generated by pipeline-runners (Pool.actionsCache): the job's caches go to the cluster's cache server.
set -u
host=` + serviceFQDN(actionsCacheName, namespace, clusterDomain) + `
url=` + actionsCacheURL(namespace, clusterDomain) + `
if ! getent ahosts "$host." > /dev/null 2>&1; then
  echo "actions-cache: $host. does not resolve without search domains; caches go to GitHub" >&2
  exit 0
fi
if ! curl -fsS --max-time 5 -o /dev/null "${url}health"; then
  echo "actions-cache: $url does not answer; caches go to GitHub" >&2
  exit 0
fi
if [ -z "${GITHUB_ENV:-}" ] || ! echo "ACTIONS_RESULTS_URL=$url" >> "$GITHUB_ENV"; then
  echo "actions-cache: could not set ACTIONS_RESULTS_URL; caches go to GitHub" >&2
  exit 0
fi
echo "actions-cache: caches go to $url"
`
}

// utf16Pattern is a sed regular expression matching s in UTF-16LE, as .NET keeps string literals.
func utf16Pattern(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		fmt.Fprintf(&b, "\\x%02X\\x00", c)
	}
	return b.String()
}

// runnerPatchCommand rewrites the runner's ACTIONS_RESULTS_URL to ACTIONS_RESULTS_ORL before it
// starts; see the top of this file. The names are the same length, so the file's layout is
// untouched. A failure leaves the runner as it was, and its caches go to GitHub.
func runnerPatchCommand() string {
	return "sed -i 's/" + utf16Pattern("ACTIONS_RESULTS_URL") + "/" + utf16Pattern("ACTIONS_RESULTS_ORL") + "/g' " + runnerWorkerDLL +
		" || echo 'actions-cache: could not patch the runner; caches go to GitHub' >&2; "
}

// newActionsCache creates the cache server's volume, Deployment and Service in the controller's
// namespace.
func newActionsCache(ctx *pulumi.Context, name, namespace, clusterDomain string, c ActionsCache, opts ...pulumi.ResourceOption) error {
	s, err := checkActionsCache(c)
	if err != nil {
		return err
	}
	labels := pulumi.StringMap{"app": pulumi.String(actionsCacheName)}
	meta := &metav1.ObjectMetaArgs{Name: pulumi.String(actionsCacheName), Namespace: pulumi.String(namespace)}
	claim := &corev1.PersistentVolumeClaimSpecArgs{
		AccessModes: pulumi.StringArray{pulumi.String("ReadWriteOnce")},
		Resources: &corev1.VolumeResourceRequirementsArgs{
			Requests: pulumi.StringMap{"storage": pulumi.String(orDefault(c.Size, defaultActionsCacheSize))},
		},
	}
	if class := orDefault(c.StorageClassName, ""); class != "" {
		claim.StorageClassName = pulumi.String(class)
	}
	pvc, err := corev1.NewPersistentVolumeClaim(ctx, name+"-"+actionsCacheName, &corev1.PersistentVolumeClaimArgs{
		Metadata: meta,
		Spec:     claim,
	}, opts...)
	if err != nil {
		return err
	}
	env := corev1.EnvVarArray{}
	for _, e := range envList(actionsCacheEnv(namespace, clusterDomain, s)) {
		kv := e.(map[string]any)
		env = append(env, &corev1.EnvVarArgs{Name: pulumi.String(kv["name"].(string)), Value: pulumi.String(kv["value"].(string))})
	}
	probe := &corev1.ProbeArgs{HttpGet: &corev1.HTTPGetActionArgs{Path: pulumi.String("/health"), Port: pulumi.Int(actionsCachePort)}}
	pod := &corev1.PodSpecArgs{
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		SecurityContext: &corev1.PodSecurityContextArgs{
			RunAsNonRoot: pulumi.Bool(true),
			RunAsUser:    pulumi.Int(actionsCacheUID),
			RunAsGroup:   pulumi.Int(actionsCacheUID),
			FsGroup:      pulumi.Int(actionsCacheUID),
		},
		Containers: corev1.ContainerArray{&corev1.ContainerArgs{
			Name:            pulumi.String("server"),
			Image:           pulumi.String(orDefault(c.Image, DefaultActionsCacheImage)),
			ImagePullPolicy: pulumi.String("IfNotPresent"),
			Env:             env,
			Ports:           corev1.ContainerPortArray{&corev1.ContainerPortArgs{Name: pulumi.String("http"), ContainerPort: pulumi.Int(actionsCachePort)}},
			ReadinessProbe:  probe,
			LivenessProbe:   probe,
			Resources: &corev1.ResourceRequirementsArgs{
				Requests: pulumi.StringMap{"cpu": pulumi.String("20m"), "memory": pulumi.String("64Mi")},
				Limits:   pulumi.StringMap{"memory": pulumi.String("1Gi")},
			},
			SecurityContext: &corev1.SecurityContextArgs{
				AllowPrivilegeEscalation: pulumi.Bool(false),
				Privileged:               pulumi.Bool(false),
				ReadOnlyRootFilesystem:   pulumi.Bool(true),
				Capabilities:             &corev1.CapabilitiesArgs{Drop: pulumi.StringArray{pulumi.String("ALL")}},
				SeccompProfile:           &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")},
			},
			VolumeMounts: corev1.VolumeMountArray{
				&corev1.VolumeMountArgs{Name: pulumi.String("data"), MountPath: pulumi.String(actionsCacheDataDir)},
				&corev1.VolumeMountArgs{Name: pulumi.String("tmp"), MountPath: pulumi.String("/tmp")},
			},
		}},
		Volumes: corev1.VolumeArray{
			&corev1.VolumeArgs{
				Name:                  pulumi.String("data"),
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSourceArgs{ClaimName: pvc.Metadata.Name().Elem()},
			},
			&corev1.VolumeArgs{Name: pulumi.String("tmp"), EmptyDir: &corev1.EmptyDirVolumeSourceArgs{}},
		},
	}
	if class := orDefault(c.PriorityClassName, ""); class != "" {
		pod.PriorityClassName = pulumi.String(class)
	}
	// Recreate: the volume is ReadWriteOnce, and SQLite takes one writer.
	if _, err := appsv1.NewDeployment(ctx, name+"-"+actionsCacheName, &appsv1.DeploymentArgs{
		Metadata: meta,
		Spec: &appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(1),
			Strategy: &appsv1.DeploymentStrategyArgs{Type: pulumi.String("Recreate")},
			Selector: &metav1.LabelSelectorArgs{MatchLabels: labels},
			Template: &corev1.PodTemplateSpecArgs{Metadata: &metav1.ObjectMetaArgs{Labels: labels}, Spec: pod},
		},
	}, opts...); err != nil {
		return err
	}
	_, err = corev1.NewService(ctx, name+"-"+actionsCacheName, &corev1.ServiceArgs{
		Metadata: meta,
		Spec: &corev1.ServiceSpecArgs{
			Selector: labels,
			Ports: corev1.ServicePortArray{&corev1.ServicePortArgs{
				Name: pulumi.String("http"), Port: pulumi.Int(80), TargetPort: pulumi.Int(actionsCachePort),
			}},
		},
	}, opts...)
	return err
}

func checkPoolActionsCache(c PoolActionsCache) error {
	if namespace := poolActionsCacheNamespace(c); !namespacePattern.MatchString(namespace) {
		return fmt.Errorf("actionsCache.namespace %q must be a namespace name", namespace)
	}
	return nil
}
