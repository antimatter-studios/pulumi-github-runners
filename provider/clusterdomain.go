package pipelinerunners

import (
	"fmt"
	"regexp"
)

// Every in-cluster URL the plugin hands a job (the crates mirror, the actions cache, the registry
// mirror) names its Service fully: <service>.<namespace>.svc.<clusterDomain>. A shorter name such as
// crates-mirror.arc-systems.svc works only through the pod's resolv.conf search domains, and runner
// pods use ndots:1 (podTemplate), so a dotted name is looked up as given first. glibc falls back to
// the search domains when that fails; musl does not search a name with ndots or more dots at all. A
// static musl binary (cargo-semver-checks from taiki-e/install-action) failed on the Ryzen with
// "failed to lookup address information: Name does not resolve" for the crates mirror's short name
// while curl in the job-started hook, on glibc, reached it (2026-11-28).

const defaultClusterDomain = "cluster.local"

// clusterDomainPattern is a DNS domain without a trailing dot, as Kubernetes' --cluster-domain.
var clusterDomainPattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)

func clusterDomainOf(d *string) string { return orDefault(d, defaultClusterDomain) }

func checkClusterDomain(d *string) error {
	if v := clusterDomainOf(d); !clusterDomainPattern.MatchString(v) || len(v) > 200 {
		return fmt.Errorf("clusterDomain %q must be a DNS domain without a trailing dot, such as %s", v, defaultClusterDomain)
	}
	return nil
}

// serviceFQDN is a Service's fully qualified name, which resolves without search domains.
func serviceFQDN(service, namespace, clusterDomain string) string {
	return service + "." + namespace + ".svc." + clusterDomain
}
