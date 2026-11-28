package githubrunners

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
	appsv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/apps/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi-tls/sdk/v5/go/tls"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// Every runner pod starts with an empty CARGO_HOME, so every Rust job downloads its whole lockfile
// from crates.io again: the sparse index (one file per crate) and every .crate. The crates mirror is
// a pull-through cache for both in the cluster, nginx's proxy_cache in front of index.crates.io and
// static.crates.io, and the job-started hook points cargo at it with source replacement, which cargo
// reads only from config files.
//
// HTTPS, with a CA the plugin makes, because cargo opens at most two connections per host
// (http_async.rs: set_max_host_connections(2)) and gets HTTP/2 only over TLS. Over plain HTTP/1.1
// that is two requests in flight for a thousand index files and a thousand crates: on the Ryzen a
// cold `cargo fetch` of nushell's lockfile (1011 packages) took 39-46 s through a plain-HTTP
// mirror against 8-19 s from crates.io, and a warm one stalled to 18 s whenever the index's TTL had
// passed, because nginx holds a keep-alive connection until its background refresh finishes. Over
// HTTP/2 the same fetch took 14 s cold and 3.9-5.0 s warm (median 4.1 s; crates.io 7.1 s), expired
// index or not (2026-11-28).
//
// Anonymous only, like the registry mirror: crates.io is public, and the mirror holds no token.

// DefaultCratesMirrorImage is nginx's unprivileged build, from GHCR, pinned by digest. 1.27.3 or
// later: upstream servers re-resolve their names (`resolve`) in the open-source build.
const DefaultCratesMirrorImage = "ghcr.io/nginx/nginx-unprivileged:1.30.8-alpine@sha256:637c35e46af7bc0dd3d3bcf7162e004e13ab3b370fde7cd416e2ac410b5a985a"

const (
	cratesMirrorName = "crates-mirror"
	// cratesMirrorPort is the container's TLS port; the Service serves it on 443.
	cratesMirrorPort        = 8443
	defaultCratesMirrorSize = "20Gi"
	// A crate file never changes, so the TTL is how long one nobody downloads stays: 30 days since
	// its last download, least recently used first when the volume is full.
	defaultCratesMirrorTTL = "720h"
	// How long the index's answer for one crate is used before nginx asks crates.io again. After it,
	// a request still gets the cached answer while nginx refreshes it in the background, so a
	// version published in the last minute or so can be missing for one more job.
	defaultCratesMirrorIndexTTL = "1m"
	cratesMirrorDataDir         = "/var/cache/crates"
	cratesMirrorConfigDir       = "/etc/crates-mirror"
	cratesMirrorTLSDir          = "/etc/crates-mirror-tls"
	// The hook's files in the hooks ConfigMap.
	cratesMirrorHookFile = "crates-mirror.sh"
	cratesMirrorCAFile   = "crates-mirror-ca.pem"
	// cratesMirrorWorkDir holds the cargo config the hook writes: the runner's work directory, the
	// parent of every checkout, which jobs' containers see as /__w. Not ~/.cargo, which jobs cache
	// with actions/cache and restore on runners without the mirror.
	cratesMirrorWorkDir = "/home/runner/_work"
	// Ten years: the CA and the server certificate are the cluster's own. Pulumi renews the server
	// certificate on the first deploy in its last 30 days.
	cratesMirrorCertHours   = 87600
	cratesMirrorRenewHours  = 720
	cratesMirrorNginxUID    = 101
	cratesMirrorKeysZoneMiB = 64
)

// CratesMirror is the cluster's pull-through cache for crates.io.
type CratesMirror struct {
	Size              *string `pulumi:"size,optional"`
	TTL               *string `pulumi:"ttl,optional"`
	IndexTTL          *string `pulumi:"indexTtl,optional"`
	Image             *string `pulumi:"image,optional"`
	StorageClassName  *string `pulumi:"storageClassName,optional"`
	PriorityClassName *string `pulumi:"priorityClassName,optional"`
}

func (m *CratesMirror) Annotate(an infer.Annotator) {
	an.Describe(&m.Size, "The cache volume's size. Default "+defaultCratesMirrorSize+". nginx keeps the cache under 90% of it, evicting the least recently used crate first. Whether the volume is held to its size is the StorageClass's business: local-path does not enforce it.")
	an.Describe(&m.TTL, "How long a crate file nobody downloads stays cached, counted from its last download, e.g. 720h. Default "+defaultCratesMirrorTTL+".")
	an.Describe(&m.IndexTTL, "How long the index's answer for a crate is used before crates.io is asked again, e.g. 1m. Default "+defaultCratesMirrorIndexTTL+". Past it the cached answer is still served while nginx refreshes it, so a version published within the TTL can be missing for one more job.")
	an.Describe(&m.Image, "The nginx image, 1.27.3 or later, pinned by digest. Default: nginx-unprivileged 1.30.8 from GHCR. It must run as UID 101 and listen as nginx's unprivileged build does.")
	an.Describe(&m.StorageClassName, "The cache volume's StorageClass. Default: the cluster's default class.")
	an.Describe(&m.PriorityClassName, "The mirror pod's PriorityClass. Default: none. The class must exist.")
}

// PoolCratesMirror has each job's cargo fetch crates.io through a Controller's cratesMirror.
type PoolCratesMirror struct {
	Namespace     *string            `pulumi:"namespace,optional"`
	CACertificate pulumi.StringInput `pulumi:"caCertificate"`
}

func (m *PoolCratesMirror) Annotate(an infer.Annotator) {
	an.Describe(&m.Namespace, "The namespace of the Controller that runs the mirror. Default arc-systems.")
	an.Describe(&m.CACertificate, "The mirror's CA certificate (PEM): the Controller's cratesMirrorCaCertificate output.")
}

func poolCratesMirrorNamespace(m PoolCratesMirror) string {
	return orDefault(m.Namespace, "arc-systems")
}

// cratesMirrorHost is the mirror's fully qualified Service name, which jobs use (see
// clusterdomain.go).
func cratesMirrorHost(namespace, clusterDomain string) string {
	return serviceFQDN(cratesMirrorName, namespace, clusterDomain)
}

// cratesMirrorDNSNames are the names the server certificate covers: the fully qualified name jobs
// use, and the shorter ones, which a client inside the cluster may still use through its search
// domains. The order is v0.7.0's, so the default domain's certificate request is unchanged.
func cratesMirrorDNSNames(namespace, clusterDomain string) []string {
	short := cratesMirrorName + "." + namespace + ".svc"
	return []string{short, cratesMirrorHost(namespace, clusterDomain), cratesMirrorName + "." + namespace}
}

// cratesMirrorSettings are a mirror's checked inputs.
type cratesMirrorSettings struct {
	maxSizeBytes int64
	ttl          time.Duration
	indexTTL     time.Duration
}

func checkCratesMirror(m CratesMirror) (cratesMirrorSettings, error) {
	var s cratesMirrorSettings
	size := orDefault(m.Size, defaultCratesMirrorSize)
	bytes, err := quantityBytes(size)
	if err != nil {
		return s, fmt.Errorf("cratesMirror.size %q: %w", size, err)
	}
	// A floor, so the keys zone and nginx's temporary files always fit beside the cache.
	if bytes < 1<<30 {
		return s, fmt.Errorf("cratesMirror.size %q must be at least 1Gi", size)
	}
	s.maxSizeBytes = bytes / 10 * 9
	for _, d := range []struct {
		field, value string
		out          *time.Duration
	}{
		{"ttl", orDefault(m.TTL, defaultCratesMirrorTTL), &s.ttl},
		{"indexTtl", orDefault(m.IndexTTL, defaultCratesMirrorIndexTTL), &s.indexTTL},
	} {
		v, err := time.ParseDuration(d.value)
		if err != nil || v < time.Second {
			return s, fmt.Errorf("cratesMirror.%s %q must be a duration of at least 1s, such as 720h", d.field, d.value)
		}
		*d.out = v
	}
	return s, nil
}

var quantityPattern = regexp.MustCompile(`^([0-9]+)(Ki|Mi|Gi|Ti|Pi|k|M|G|T|P)?$`)

// quantityBytes is a Kubernetes storage quantity in bytes, for the whole-number forms a volume size
// is written in (20Gi, 500M).
func quantityBytes(q string) (int64, error) {
	m := quantityPattern.FindStringSubmatch(q)
	if m == nil {
		return 0, fmt.Errorf("must be a whole number of bytes with an optional unit, such as 20Gi")
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return 0, err
	}
	unit := map[string]int64{"": 1, "k": 1e3, "M": 1e6, "G": 1e9, "T": 1e12, "P": 1e15,
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40, "Pi": 1 << 50}[m[2]]
	if n > (1<<62)/unit {
		return 0, fmt.Errorf("is too large")
	}
	return n * unit, nil
}

func nginxSeconds(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) + "s" }

// cratesMirrorNginxConf is the mirror's nginx.conf. @RESOLVER@ is the pod's DNS server, which the
// container's command fills in from /etc/resolv.conf at start: nginx re-resolves the upstream names
// itself (crates.io sits behind CDNs whose addresses change), and needs an address to ask.
//
// The index's config.json is the mirror's own, with dl pointing back at the mirror on the scheme
// and host cargo asked for, so cargo downloads every .crate through it as well. Paths under
// /crates/ are static.crates.io's, which is what that dl template asks for.
func cratesMirrorNginxConf(s cratesMirrorSettings) string {
	return `# Generated by github-runners (Controller.cratesMirror).
worker_processes auto;
pid /tmp/nginx.pid;
error_log /dev/stderr warn;
events {
  worker_connections 4096;
}
http {
  access_log off;
  client_body_temp_path /tmp/client_temp;
  proxy_temp_path ` + cratesMirrorDataDir + `/tmp;
  fastcgi_temp_path /tmp/fastcgi_temp;
  uwsgi_temp_path /tmp/uwsgi_temp;
  scgi_temp_path /tmp/scgi_temp;
  resolver @RESOLVER@ valid=60s ipv6=off;
  sendfile on;
  tcp_nopush on;
  keepalive_requests 100000;
  server_tokens off;

  # Least recently used out first once the cache passes max_size; a file nobody asked for within
  # inactive goes too.
  proxy_cache_path ` + cratesMirrorDataDir + `/cache levels=1:2 keys_zone=crates:` + strconv.Itoa(cratesMirrorKeysZoneMiB) + `m max_size=` + strconv.FormatInt(s.maxSizeBytes, 10) + ` inactive=` + nginxSeconds(s.ttl) + ` use_temp_path=off;
  proxy_cache crates;
  proxy_cache_key $proxy_host$uri;
  # One upstream fetch per file, however many jobs ask for it at once.
  proxy_cache_lock on;
  proxy_cache_lock_timeout 120s;
  proxy_cache_lock_age 120s;
  # crates.io down or slow: what the cache has still answers.
  proxy_cache_use_stale error timeout updating http_500 http_502 http_503 http_504;
  proxy_cache_background_update on;
  proxy_cache_revalidate on;
  # The cache's lifetimes are the inputs', not crates.io's headers.
  proxy_ignore_headers Cache-Control Expires Set-Cookie Vary;
  proxy_hide_header Set-Cookie;
  proxy_http_version 1.1;
  proxy_set_header Connection "";
  proxy_ssl_server_name on;
  proxy_ssl_verify on;
  proxy_ssl_verify_depth 4;
  proxy_ssl_trusted_certificate /etc/ssl/certs/ca-certificates.crt;
  proxy_ssl_session_reuse on;
  proxy_connect_timeout 10s;

  upstream index_crates_io {
    zone index_crates_io 64k;
    server index.crates.io:443 resolve;
    keepalive 32;
  }
  upstream static_crates_io {
    zone static_crates_io 64k;
    server static.crates.io:443 resolve;
    keepalive 32;
  }

  server {
    listen ` + strconv.Itoa(cratesMirrorPort) + ` ssl;
    http2 on;
    ssl_certificate ` + cratesMirrorTLSDir + `/tls.crt;
    ssl_certificate_key ` + cratesMirrorTLSDir + `/tls.key;
    ssl_protocols TLSv1.2 TLSv1.3;
    http2_max_concurrent_streams 256;

    location = /healthz {
      default_type text/plain;
      return 200 "ok\n";
    }
    location = /index/config.json {
      default_type application/json;
      return 200 '{"dl":"$scheme://$host/crates/{crate}/{crate}-{version}.crate","api":"https://crates.io"}\n';
    }
    location /index/ {
      rewrite ^/index/(.*)$ /$1 break;
      proxy_pass https://index_crates_io;
      proxy_ssl_name index.crates.io;
      proxy_set_header Host index.crates.io;
      proxy_cache_valid 200 404 410 ` + nginxSeconds(s.indexTTL) + `;
      add_header X-Cache-Status $upstream_cache_status always;
    }
    location /crates/ {
      proxy_pass https://static_crates_io;
      proxy_ssl_name static.crates.io;
      proxy_set_header Host static.crates.io;
      # A published crate file never changes.
      proxy_cache_valid 200 3650d;
      add_header X-Cache-Status $upstream_cache_status always;
    }
    location / {
      return 404;
    }
  }
}
`
}

// cratesMirrorCommand starts nginx with the pod's DNS server put into its config.
func cratesMirrorCommand() []string {
	return []string{"sh", "-c", `set -e; resolver=$(awk '/^nameserver/ {print $2; exit}' /etc/resolv.conf); ` +
		`mkdir -p ` + cratesMirrorDataDir + `/tmp ` + cratesMirrorDataDir + `/cache; ` +
		`sed "s/@RESOLVER@/$resolver/" ` + cratesMirrorConfigDir + `/nginx.conf > /tmp/nginx.conf; ` +
		`exec nginx -c /tmp/nginx.conf -g 'daemon off;'`}
}

// cratesMirrorHook is the job-started step that points cargo at the mirror, and only when the
// mirror answers, so a mirror that is down costs a job nothing but crates.io's speed. It never fails
// the job.
//
// The config goes into the runner's work directory, the parent of every checkout: cargo reads
// .cargo/config.toml from each directory above the one it runs in, so it applies to every job step
// (they run in the checkout), and to container jobs, which see the directory as /__w. A repository's
// own .cargo/config.toml is nearer and wins. registry.default = "crates-io" keeps `cargo publish`
// working: with crates-io replaced and no --registry, cargo refuses ("crates-io is replaced with
// remote registry ...; include `--registry crates-io`"), and the default counts as one. cainfo
// replaces cargo's CA store, so it is the system's bundle plus the mirror's CA, and is relative, to
// the directory holding .cargo, so the same file serves /__w.
//
// host is the mirror's fully qualified name, the one cargo gets. Before curl, the hook resolves it
// with a trailing dot, so without search domains, as a static musl binary resolves it: curl, on
// glibc, would reach the mirror through the search domains even with a name musl cannot resolve.
func cratesMirrorHook(host string) string {
	return `#!/bin/bash
# Generated by github-runners (Pool.cratesMirror): cargo fetches crates.io through the cluster's cache.
set -u
host=` + host + `
url=https://` + host + `
ca=` + hooksDir + `/` + cratesMirrorCAFile + `
if ! getent ahosts "$host." > /dev/null 2>&1; then
  echo "crates-mirror: $host. does not resolve without search domains; cargo uses crates.io itself" >&2
  exit 0
fi
if ! curl -fsS --max-time 5 --cacert "$ca" -o /dev/null "$url/index/config.json"; then
  echo "crates-mirror: $url does not answer; cargo uses crates.io itself" >&2
  exit 0
fi
dir=` + cratesMirrorWorkDir + `/.cargo
mkdir -p "$dir" || exit 0
bundle=/etc/ssl/certs/ca-certificates.crt
[ -r "$bundle" ] || bundle=/etc/pki/tls/certs/ca-bundle.crt
if ! cat "$bundle" "$ca" > "$dir/crates-mirror-ca-bundle.pem"; then
  echo "crates-mirror: could not write the CA bundle; cargo uses crates.io itself" >&2
  exit 0
fi
cat > "$dir/config.toml" <<EOF
# Written by the job-started hook (github-runners Pool.cratesMirror): crates.io through the cluster's cache.
[source.crates-io]
replace-with = "crates-mirror"

[source.crates-mirror]
registry = "sparse+$url/index/"

[registry]
default = "crates-io"

[http]
cainfo = ".cargo/crates-mirror-ca-bundle.pem"
EOF
echo "crates-mirror: cargo fetches crates.io through $url"
`
}

// newCratesMirror creates the mirror's CA and certificate, config, volume, Deployment and Service in
// the controller's namespace, and returns the CA certificate for the pools.
func newCratesMirror(ctx *pulumi.Context, name, namespace, clusterDomain string, m CratesMirror, opts ...pulumi.ResourceOption) (pulumi.StringOutput, error) {
	s, err := checkCratesMirror(m)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	caKey, err := tls.NewPrivateKey(ctx, name+"-"+cratesMirrorName+"-ca", &tls.PrivateKeyArgs{
		Algorithm: pulumi.String("ECDSA"), EcdsaCurve: pulumi.StringPtr("P256"),
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	ca, err := tls.NewSelfSignedCert(ctx, name+"-"+cratesMirrorName+"-ca", &tls.SelfSignedCertArgs{
		PrivateKeyPem:       caKey.PrivateKeyPem,
		IsCaCertificate:     pulumi.BoolPtr(true),
		MaxPathLength:       pulumi.IntPtr(0),
		SetSubjectKeyId:     pulumi.BoolPtr(true),
		ValidityPeriodHours: pulumi.Int(cratesMirrorCertHours),
		AllowedUses:         pulumi.ToStringArray([]string{"cert_signing", "crl_signing"}),
		Subject: &tls.SelfSignedCertSubjectArgs{
			CommonName:   pulumi.StringPtr("github-runners crates mirror CA (" + namespace + ")"),
			Organization: pulumi.StringPtr("github-runners"),
		},
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	serverKey, err := tls.NewPrivateKey(ctx, name+"-"+cratesMirrorName+"-server", &tls.PrivateKeyArgs{
		Algorithm: pulumi.String("ECDSA"), EcdsaCurve: pulumi.StringPtr("P256"),
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	csr, err := tls.NewCertRequest(ctx, name+"-"+cratesMirrorName+"-server", &tls.CertRequestArgs{
		PrivateKeyPem: serverKey.PrivateKeyPem,
		DnsNames:      pulumi.ToStringArray(cratesMirrorDNSNames(namespace, clusterDomain)),
		// v0.7.0's, so the certificate request is unchanged: clients check the names above.
		Subject: &tls.CertRequestSubjectArgs{CommonName: pulumi.StringPtr(cratesMirrorName + "." + namespace + ".svc")},
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	cert, err := tls.NewLocallySignedCert(ctx, name+"-"+cratesMirrorName+"-server", &tls.LocallySignedCertArgs{
		CertRequestPem:      csr.CertRequestPem,
		CaCertPem:           ca.CertPem,
		CaPrivateKeyPem:     caKey.PrivateKeyPem,
		ValidityPeriodHours: pulumi.Int(cratesMirrorCertHours),
		EarlyRenewalHours:   pulumi.IntPtr(cratesMirrorRenewHours),
		AllowedUses:         pulumi.ToStringArray([]string{"digital_signature", "key_encipherment", "server_auth"}),
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}

	labels := pulumi.StringMap{"app": pulumi.String(cratesMirrorName)}
	meta := &metav1.ObjectMetaArgs{Name: pulumi.String(cratesMirrorName), Namespace: pulumi.String(namespace)}
	secret, err := corev1.NewSecret(ctx, name+"-"+cratesMirrorName+"-tls", &corev1.SecretArgs{
		Metadata:   &metav1.ObjectMetaArgs{Name: pulumi.String(cratesMirrorName + "-tls"), Namespace: pulumi.String(namespace)},
		Type:       pulumi.String("kubernetes.io/tls"),
		StringData: pulumi.StringMap{"tls.crt": cert.CertPem, "tls.key": serverKey.PrivateKeyPem},
	}, append(opts, fixedName)...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	conf := cratesMirrorNginxConf(s)
	config, err := corev1.NewConfigMap(ctx, name+"-"+cratesMirrorName, &corev1.ConfigMapArgs{
		Metadata: meta,
		Data:     pulumi.StringMap{"nginx.conf": pulumi.String(conf)},
	}, append(opts, fixedName)...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}
	claim := &corev1.PersistentVolumeClaimSpecArgs{
		AccessModes: pulumi.StringArray{pulumi.String("ReadWriteOnce")},
		Resources: &corev1.VolumeResourceRequirementsArgs{
			Requests: pulumi.StringMap{"storage": pulumi.String(orDefault(m.Size, defaultCratesMirrorSize))},
		},
	}
	if class := orDefault(m.StorageClassName, ""); class != "" {
		claim.StorageClassName = pulumi.String(class)
	}
	pvc, err := corev1.NewPersistentVolumeClaim(ctx, name+"-"+cratesMirrorName, &corev1.PersistentVolumeClaimArgs{
		Metadata: meta,
		Spec:     claim,
	}, opts...)
	if err != nil {
		return pulumi.StringOutput{}, err
	}

	probe := &corev1.ProbeArgs{HttpGet: &corev1.HTTPGetActionArgs{
		Path: pulumi.String("/healthz"), Port: pulumi.Int(cratesMirrorPort), Scheme: pulumi.String("HTTPS"),
	}}
	pod := &corev1.PodSpecArgs{
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		SecurityContext: &corev1.PodSecurityContextArgs{
			RunAsNonRoot: pulumi.Bool(true),
			RunAsUser:    pulumi.Int(cratesMirrorNginxUID),
			RunAsGroup:   pulumi.Int(cratesMirrorNginxUID),
			FsGroup:      pulumi.Int(cratesMirrorNginxUID),
		},
		Containers: corev1.ContainerArray{&corev1.ContainerArgs{
			Name:            pulumi.String("nginx"),
			Image:           pulumi.String(orDefault(m.Image, DefaultCratesMirrorImage)),
			ImagePullPolicy: pulumi.String("IfNotPresent"),
			Command:         pulumi.ToStringArray(cratesMirrorCommand()),
			Ports:           corev1.ContainerPortArray{&corev1.ContainerPortArgs{Name: pulumi.String("https"), ContainerPort: pulumi.Int(cratesMirrorPort)}},
			ReadinessProbe:  probe,
			LivenessProbe:   probe,
			Resources: &corev1.ResourceRequirementsArgs{
				Requests: pulumi.StringMap{"cpu": pulumi.String("20m"), "memory": pulumi.String("64Mi")},
				Limits:   pulumi.StringMap{"memory": pulumi.String("512Mi")},
			},
			SecurityContext: &corev1.SecurityContextArgs{
				AllowPrivilegeEscalation: pulumi.Bool(false),
				Privileged:               pulumi.Bool(false),
				ReadOnlyRootFilesystem:   pulumi.Bool(true),
				Capabilities:             &corev1.CapabilitiesArgs{Drop: pulumi.StringArray{pulumi.String("ALL")}},
				SeccompProfile:           &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")},
			},
			VolumeMounts: corev1.VolumeMountArray{
				&corev1.VolumeMountArgs{Name: pulumi.String("cache"), MountPath: pulumi.String(cratesMirrorDataDir)},
				&corev1.VolumeMountArgs{Name: pulumi.String("config"), MountPath: pulumi.String(cratesMirrorConfigDir), ReadOnly: pulumi.Bool(true)},
				&corev1.VolumeMountArgs{Name: pulumi.String("tls"), MountPath: pulumi.String(cratesMirrorTLSDir), ReadOnly: pulumi.Bool(true)},
				&corev1.VolumeMountArgs{Name: pulumi.String("tmp"), MountPath: pulumi.String("/tmp")},
			},
		}},
		Volumes: corev1.VolumeArray{
			&corev1.VolumeArgs{
				Name:                  pulumi.String("cache"),
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSourceArgs{ClaimName: pvc.Metadata.Name().Elem()},
			},
			&corev1.VolumeArgs{Name: pulumi.String("config"), ConfigMap: &corev1.ConfigMapVolumeSourceArgs{Name: config.Metadata.Name()}},
			&corev1.VolumeArgs{Name: pulumi.String("tls"), Secret: &corev1.SecretVolumeSourceArgs{SecretName: secret.Metadata.Name()}},
			&corev1.VolumeArgs{Name: pulumi.String("tmp"), EmptyDir: &corev1.EmptyDirVolumeSourceArgs{}},
		},
	}
	if class := orDefault(m.PriorityClassName, ""); class != "" {
		pod.PriorityClassName = pulumi.String(class)
	}
	// nginx reads its config and certificate at start: either changing restarts the pod.
	digest := cert.CertPem.ApplyT(func(pem string) string {
		sum := sha256.Sum256([]byte(conf + "\x00" + pem))
		return hex.EncodeToString(sum[:])
	}).(pulumi.StringOutput)
	// Recreate: the volume is ReadWriteOnce, so a rolling update's new pod could not mount it.
	if _, err := appsv1.NewDeployment(ctx, name+"-"+cratesMirrorName, &appsv1.DeploymentArgs{
		Metadata: meta,
		Spec: &appsv1.DeploymentSpecArgs{
			Replicas: pulumi.Int(1),
			Strategy: &appsv1.DeploymentStrategyArgs{Type: pulumi.String("Recreate")},
			Selector: &metav1.LabelSelectorArgs{MatchLabels: labels},
			Template: &corev1.PodTemplateSpecArgs{
				Metadata: &metav1.ObjectMetaArgs{
					Labels:      labels,
					Annotations: pulumi.StringMap{"github-runners.antimatter.studios/config-sha256": digest},
				},
				Spec: pod,
			},
		},
	}, opts...); err != nil {
		return pulumi.StringOutput{}, err
	}
	if _, err := corev1.NewService(ctx, name+"-"+cratesMirrorName, &corev1.ServiceArgs{
		Metadata: meta,
		Spec: &corev1.ServiceSpecArgs{
			Selector: labels,
			Ports: corev1.ServicePortArray{&corev1.ServicePortArgs{
				Name: pulumi.String("https"), Port: pulumi.Int(443), TargetPort: pulumi.Int(cratesMirrorPort),
			}},
		},
	}, opts...); err != nil {
		return pulumi.StringOutput{}, err
	}
	return ca.CertPem, nil
}

// pemCertificatePattern is one PEM certificate block, which is what the hook hands curl and cargo.
var pemCertificatePattern = regexp.MustCompile(`^\s*-----BEGIN CERTIFICATE-----\s+[A-Za-z0-9+/=\s]+-----END CERTIFICATE-----\s*$`)

func checkPoolCratesMirror(m PoolCratesMirror) error {
	if namespace := poolCratesMirrorNamespace(m); !namespacePattern.MatchString(namespace) {
		return fmt.Errorf("cratesMirror.namespace %q must be a namespace name", namespace)
	}
	if m.CACertificate == nil {
		return fmt.Errorf("cratesMirror.caCertificate is required: the Controller's cratesMirrorCaCertificate")
	}
	// A value a preview does not know yet is checked when it is known, on the update.
	if pem, ok := known[string](m.CACertificate); ok && !pemCertificatePattern.MatchString(pem) {
		return fmt.Errorf("cratesMirror.caCertificate must be one PEM certificate")
	}
	return nil
}

// trimmedPEM is the CA as the hook's file: one trailing newline, so the bundle the hook appends it
// to stays one certificate per block.
func trimmedPEM(pem string) string { return strings.TrimSpace(pem) + "\n" }
