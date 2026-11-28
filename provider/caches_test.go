package githubrunners

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/BurntSushi/toml"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

const testCA = "-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIUQ0E=\n-----END CERTIFICATE-----\n"

func cachedPool() PoolArgs {
	a := withApp(basePool())
	a.CratesMirror = &PoolCratesMirror{CACertificate: pulumi.String(testCA)}
	a.ActionsCache = &PoolActionsCache{}
	return a
}

func utf16le(s string) []byte {
	var b bytes.Buffer
	for _, r := range utf16.Encode([]rune(s)) {
		b.WriteByte(byte(r))
		b.WriteByte(byte(r >> 8))
	}
	return b.Bytes()
}

// The runner sets ACTIONS_RESULTS_URL from the job message after the job's environment, so the
// patch renames the string it sets, and nothing else, keeping the file's length.
func TestTheRunnerPatchRenamesOnlyTheResultsURL(t *testing.T) {
	dir := t.TempDir()
	dll := filepath.Join(dir, "Runner.Worker.dll")
	var in bytes.Buffer
	in.Write([]byte{0x4d, 0x5a, 0x00, 0x41, 0x00})
	in.Write(utf16le("ACTIONS_RESULTS_URL"))
	in.Write(utf16le("ACTIONS_RUNTIME_URL"))
	in.Write(utf16le("ACTIONS_CACHE_URL"))
	in.Write(utf16le("ACTIONS_RESULTS_URL"))
	in.WriteString("ACTIONS_RESULTS_URL") // ASCII, not a .NET string literal
	if err := os.WriteFile(dll, in.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", strings.ReplaceAll(runnerPatchCommand(), runnerWorkerDLL, dll))
	cmd.Env = append(os.Environ(), "PATH="+gnuSedPath(t, dir)+":"+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("%v: %s", err, out)
	}
	got, _ := os.ReadFile(dll)
	want := bytes.ReplaceAll(in.Bytes(), utf16le("ACTIONS_RESULTS_URL"), utf16le("ACTIONS_RESULTS_ORL"))
	if !bytes.Equal(got, want) || len(got) != in.Len() {
		t.Fatalf("patched %q\nwant    %q", got, want)
	}
	if bytes.Count(got, utf16le("ACTIONS_RESULTS_ORL")) != 2 || !bytes.Contains(got, []byte("ACTIONS_RESULTS_URL")) {
		t.Fatalf("patched %q", got)
	}
}

// A runner that cannot be patched still starts, and its caches go to GitHub.
func TestAnUnpatchableRunnerStillStarts(t *testing.T) {
	cmd := exec.Command("sh", "-c", strings.ReplaceAll(runnerPatchCommand(), runnerWorkerDLL, "/nonexistent/Runner.Worker.dll")+"echo started")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "could not patch the runner") || !strings.HasSuffix(string(out), "started\n") {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestTheActionsCacheChangesThePodOnlyWhenSet(t *testing.T) {
	plain := container(t, podTemplate(withApp(basePool())), "runner")
	if strings.Contains(strings.Join(toStrings(plain["command"].([]any)), " "), "Runner.Worker.dll") {
		t.Fatal("the runner is patched without an actions cache")
	}
	if _, ok := env(t, plain)["ACTIONS_RESULTS_URL"]; ok {
		t.Fatal("ACTIONS_RESULTS_URL without an actions cache")
	}

	a := cachedPool()
	// A pool cannot point the fallback elsewhere.
	a.Env = pulumi.ToStringMap(map[string]string{"ACTIONS_RESULTS_URL": "http://elsewhere/"})
	runner := container(t, podTemplate(a), "runner")
	command := toStrings(runner["command"].([]any))
	script := command[len(command)-1]
	if !strings.HasPrefix(script, runnerPatchCommand()) || !strings.HasSuffix(script, "exec /home/runner/run.sh") {
		t.Fatalf("command %q: the patch must come before the runner starts", script)
	}
	if got := env(t, runner)["ACTIONS_RESULTS_URL"]; got != githubResultsURL {
		t.Fatalf("ACTIONS_RESULTS_URL %q, want GitHub's own as the fallback", got)
	}
}

func TestTheJobStartedHookRunsTheCachesAfterTheChecks(t *testing.T) {
	files, err := poolHookFiles(PoolHook{Script: sp("#!/bin/sh\n")}, poolHookSteps(func() PoolArgs {
		a := cachedPool()
		a.GateClaim = &PoolGateClaim{AgentNamespace: pulumi.StringPtr("arc-systems")}
		return a
	}()))
	if err != nil {
		t.Fatal(err)
	}
	want := "#!/bin/bash\nset -euo pipefail\n" +
		"/etc/arc-hooks/reject-forks.sh\n" +
		"/etc/arc-hooks/gate-claim.sh\n" +
		"/etc/arc-hooks/crates-mirror.sh || true\n" +
		"/etc/arc-hooks/actions-cache.sh || true\n" +
		"/etc/arc-hooks/custom.sh\n"
	if files[jobStartedHook] != want {
		t.Fatalf("job-started.sh\n%s\nwant\n%s", files[jobStartedHook], want)
	}
	if !strings.Contains(files[cratesMirrorHookFile], "url=https://crates-mirror.arc-systems.svc.cluster.local\n") ||
		!strings.Contains(files[actionsCacheHookFile], "url=http://actions-cache.arc-systems.svc.cluster.local/\n") {
		t.Fatalf("hooks %v", files)
	}
	// The CA is an Output, which NewPool adds.
	if _, ok := files[cratesMirrorCAFile]; ok {
		t.Fatal("the CA is written as a plain file")
	}

	// Without the caches, their names are the pool's to use.
	if _, err := poolHookFiles(PoolHook{Files: map[string]string{cratesMirrorHookFile: "", actionsCacheHookFile: ""}}, hookSteps{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{cratesMirrorHookFile, cratesMirrorCAFile, actionsCacheHookFile} {
		if _, err := poolHookFiles(PoolHook{Files: map[string]string{name: ""}}, poolHookSteps(cachedPool())); err == nil {
			t.Errorf("hook file %s is accepted while the plugin writes it", name)
		}
	}
}

// fakeGetent is a getent on PATH that records each call in log and resolves only the name in
// resolves, so a hook test controls name resolution, and sees which name the hook asked for.
func fakeGetent(t *testing.T, resolves string) (dir, log string) {
	t.Helper()
	dir = t.TempDir()
	log = filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\n[ \"$1 $2\" = \"ahosts " + resolves + "\" ]\n"
	if err := os.WriteFile(filepath.Join(dir, "getent"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return dir, log
}

// runHook runs a generated hook script with its URLs and paths swapped for the test's, and getent
// resolving only the name in resolves.
func runHook(t *testing.T, script, resolves string, replace map[string]string, env ...string) (out, getentCalls string) {
	t.Helper()
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl is not installed")
	}
	for old, repl := range replace {
		script = strings.ReplaceAll(script, old, repl)
	}
	path := filepath.Join(t.TempDir(), "hook.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	getent, log := fakeGetent(t, resolves)
	cmd := exec.Command("bash", path)
	cmd.Env = append(os.Environ(), append(env, "PATH="+getent+":"+os.Getenv("PATH"))...)
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the hook failed the job: %v: %s", err, raw)
	}
	calls, _ := os.ReadFile(log)
	return string(raw), string(calls)
}

func TestTheActionsCacheHookSetsTheURLOnlyWhenTheServerAnswers(t *testing.T) {
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/health" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("healthy"))
	}))
	defer server.Close()
	url := actionsCacheURL("arc-systems", "cluster.local")
	const fqdn = "actions-cache.arc-systems.svc.cluster.local."
	replace := map[string]string{"url=" + url: "url=" + server.URL + "/"}

	githubEnv := filepath.Join(t.TempDir(), "github_env")
	out, calls := runHook(t, actionsCacheHook("arc-systems", "cluster.local"), fqdn, replace, "GITHUB_ENV="+githubEnv)
	if got, _ := os.ReadFile(githubEnv); string(got) != "ACTIONS_RESULTS_URL="+server.URL+"/\n" || !strings.Contains(out, "caches go to "+server.URL) {
		t.Fatalf("GITHUB_ENV %q, output %s", got, out)
	}
	// The name jobs get, resolved without search domains.
	if calls != "ahosts "+fqdn+"\n" {
		t.Fatalf("getent calls %q", calls)
	}

	// A name that resolves only through the search domains: an action in a musl container could not
	// reach the server, so the job keeps GitHub's, and curl, which could, is not asked.
	_ = os.Remove(githubEnv)
	asked.Store(0)
	out, _ = runHook(t, actionsCacheHook("arc-systems", "cluster.local"), "nothing.", replace, "GITHUB_ENV="+githubEnv)
	if _, err := os.Stat(githubEnv); err == nil || asked.Load() != 0 || !strings.Contains(out, fqdn+" does not resolve without search domains; caches go to GitHub") {
		t.Fatalf("a name musl cannot resolve still got the job's caches: %s", out)
	}

	server.Close()
	out, _ = runHook(t, actionsCacheHook("arc-systems", "cluster.local"), fqdn, replace, "GITHUB_ENV="+githubEnv)
	if _, err := os.Stat(githubEnv); err == nil || !strings.Contains(out, "caches go to GitHub") {
		t.Fatalf("a server that is down still got the job's caches: %s", out)
	}
}

// selfSignedServer is an HTTPS server answering the mirror's config.json, its CA in PEM, and the
// count of requests it got.
func selfSignedServer(t *testing.T) (*httptest.Server, string, *atomic.Int32) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/index/config.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"dl":"x"}`))
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server.StartTLS()
	return server, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), &asked
}

// The cargo config as cargo reads it.
type cargoConfig struct {
	Source map[string]struct {
		ReplaceWith string `toml:"replace-with"`
		Registry    string `toml:"registry"`
	} `toml:"source"`
	Registry struct {
		Default string `toml:"default"`
	} `toml:"registry"`
	HTTP struct {
		CAInfo string `toml:"cainfo"`
	} `toml:"http"`
}

func TestTheCratesMirrorHookWritesCargosConfigOnlyWhenTheMirrorAnswers(t *testing.T) {
	server, ca, asked := selfSignedServer(t)
	defer server.Close()
	dir := t.TempDir()
	work, hooks := filepath.Join(dir, "_work"), filepath.Join(dir, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	system := filepath.Join(dir, "system.pem")
	_ = os.WriteFile(system, []byte("# the system's CAs\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hooks, cratesMirrorCAFile), []byte(ca), 0o644)
	host := cratesMirrorHost("arc-systems", "cluster.local")
	if host != "crates-mirror.arc-systems.svc.cluster.local" {
		t.Fatalf("host %s", host)
	}
	replace := map[string]string{
		"url=https://" + host:                "url=" + server.URL,
		cratesMirrorWorkDir:                  work,
		hooksDir:                             hooks,
		"/etc/ssl/certs/ca-certificates.crt": system,
	}

	out, calls := runHook(t, cratesMirrorHook(host), host+".", replace)
	// The name cargo gets, resolved without search domains, as a static musl binary resolves it.
	if calls != "ahosts "+host+".\n" {
		t.Fatalf("getent calls %q", calls)
	}
	var conf cargoConfig
	if _, err := toml.DecodeFile(filepath.Join(work, ".cargo", "config.toml"), &conf); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if conf.Source["crates-io"].ReplaceWith != "crates-mirror" || conf.Source["crates-mirror"].Registry != "sparse+"+server.URL+"/index/" {
		t.Fatalf("sources %+v", conf.Source)
	}
	// Without it, cargo publish refuses a replaced crates-io.
	if conf.Registry.Default != "crates-io" {
		t.Fatalf("registry.default %q", conf.Registry.Default)
	}
	// Relative to the directory holding .cargo, so the same file serves container jobs at /__w.
	if conf.HTTP.CAInfo != ".cargo/crates-mirror-ca-bundle.pem" {
		t.Fatalf("cainfo %q", conf.HTTP.CAInfo)
	}
	bundle, _ := os.ReadFile(filepath.Join(work, conf.HTTP.CAInfo))
	if string(bundle) != "# the system's CAs\n"+ca {
		t.Fatalf("bundle %q: the system's CAs and the mirror's", bundle)
	}

	// A name that resolves only through the search domains, as crates-mirror.arc-systems.svc did
	// in v0.7.0: curl on glibc reached the mirror, and cargo-semver-checks, a static musl binary,
	// failed with "Name does not resolve". cargo stays on crates.io, and curl is not asked.
	_ = os.RemoveAll(work)
	asked.Store(0)
	out, _ = runHook(t, cratesMirrorHook(host), "nothing.", replace)
	if _, err := os.Stat(filepath.Join(work, ".cargo")); err == nil || asked.Load() != 0 ||
		!strings.Contains(out, host+". does not resolve without search domains; cargo uses crates.io itself") {
		t.Fatalf("a name musl cannot resolve got the job's cargo: %s", out)
	}

	server.Close()
	out, _ = runHook(t, cratesMirrorHook(host), host+".", replace)
	if _, err := os.Stat(filepath.Join(work, ".cargo")); err == nil || !strings.Contains(out, "cargo uses crates.io itself") {
		t.Fatalf("a mirror that is down got the job's cargo: %s", out)
	}
}

func TestCratesMirrorNginxConf(t *testing.T) {
	s, err := checkCratesMirror(CratesMirror{Size: sp("10Gi"), TTL: sp("48h"), IndexTTL: sp("90s")})
	if err != nil {
		t.Fatal(err)
	}
	conf := cratesMirrorNginxConf(s)
	for _, want := range []string{
		"listen 8443 ssl;", "http2 on;",
		"max_size=9663676416 inactive=172800s",
		"proxy_cache_valid 200 404 410 90s;",
		"server index.crates.io:443 resolve;", "server static.crates.io:443 resolve;",
		"proxy_ssl_verify on;",
		`{"dl":"$scheme://$host/crates/{crate}/{crate}-{version}.crate","api":"https://crates.io"}`,
		"resolver @RESOLVER@",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("nginx.conf lacks %q", want)
		}
	}
	if strings.Contains(conf, "listen 80") || strings.Contains(conf, "listen 8080") {
		t.Fatal("a plain-HTTP listener: cargo gets only HTTP/1.1 there")
	}
}

// nginx itself accepts the config, when Docker can run its image.
func TestCratesMirrorNginxConfParses(t *testing.T) {
	if testing.Short() || exec.Command("docker", "info").Run() != nil {
		t.Skip("Docker is not available")
	}
	s, _ := checkCratesMirror(CratesMirror{})
	dir := t.TempDir()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	keyDER, _ := x509.MarshalECPrivateKey(key)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"x"}}
	der, _ := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	for name, data := range map[string][]byte{
		"nginx.conf": []byte(strings.ReplaceAll(cratesMirrorNginxConf(s), "@RESOLVER@", "127.0.0.1")),
		"tls.crt":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		"tls.key":    pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command("docker", "run", "--rm", "--user", "101",
		"-v", filepath.Join(dir, "nginx.conf")+":"+cratesMirrorConfigDir+"/nginx.conf:ro",
		"-v", dir+":"+cratesMirrorTLSDir+":ro",
		"--tmpfs", cratesMirrorDataDir+":uid=101", "--tmpfs", "/tmp:uid=101",
		DefaultCratesMirrorImage, "sh", "-c",
		"mkdir -p "+cratesMirrorDataDir+"/tmp "+cratesMirrorDataDir+"/cache && nginx -t -c "+cratesMirrorConfigDir+"/nginx.conf").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "test is successful") {
		t.Fatalf("nginx -t: %v: %s", err, out)
	}
}

func TestCheckCratesMirrorAndActionsCache(t *testing.T) {
	for _, m := range []CratesMirror{{Size: sp("20GB")}, {Size: sp("512Mi")}, {TTL: sp("forever")}, {IndexTTL: sp("0")}, {TTL: sp("-1h")}} {
		if _, err := checkCratesMirror(m); err == nil {
			t.Errorf("cratesMirror %+v accepted", m)
		}
	}
	for _, c := range []ActionsCache{{Size: sp("1.5Gi")}, {Size: sp("100Mi")}, {TTL: sp("90m")}, {TTL: sp("-24h")}, {TTL: sp("7d")}} {
		if _, err := checkActionsCache(c); err == nil {
			t.Errorf("actionsCache %+v accepted", c)
		}
	}
	s, err := checkActionsCache(ActionsCache{})
	if err != nil || s.maxSizeBytes != 50<<30/10*9 || s.ttlDays != "30" {
		t.Fatalf("defaults %+v %v", s, err)
	}
	if s, _ := checkActionsCache(ActionsCache{TTL: sp("36h")}); s.ttlDays != "1.5" {
		t.Fatalf("36h is %s days", s.ttlDays)
	}
	if s, _ := checkActionsCache(ActionsCache{TTL: sp("0")}); s.ttlDays != "0" {
		t.Fatalf("0 is %s days", s.ttlDays)
	}
	for q, want := range map[string]int64{"20Gi": 20 << 30, "500M": 500e6, "1Ti": 1 << 40, "1073741824": 1 << 30} {
		if got, err := quantityBytes(q); err != nil || got != want {
			t.Errorf("%s = %d, %v", q, got, err)
		}
	}
}

func TestCheckPoolRefusesABadCratesMirror(t *testing.T) {
	for _, m := range []*PoolCratesMirror{
		{},
		{CACertificate: pulumi.String("not a certificate")},
		{CACertificate: pulumi.String(testCA), Namespace: sp("Not_A_Namespace")},
	} {
		a := withApp(basePool())
		a.CratesMirror = m
		if err := checkPool(a); err == nil || !strings.Contains(err.Error(), "cratesMirror") {
			t.Errorf("%+v: %v", m, err)
		}
	}
	a := withApp(basePool())
	a.ActionsCache = &PoolActionsCache{Namespace: sp("-bad")}
	if err := checkPool(a); err == nil || !strings.Contains(err.Error(), "actionsCache.namespace") {
		t.Fatal(err)
	}
}

// Both addresses are private, which blockPrivate refuses unless the policy allows them.
func TestThePoolsNetworkPolicyLetsRunnersReachTheCaches(t *testing.T) {
	a := cachedPool()
	a.NetworkPolicy = &PoolNetworkPolicy{}
	allow := poolNetworkPolicy(a).Allow
	if len(allow) != 2 {
		t.Fatalf("allow %+v", allow)
	}
	want := map[string]int{cratesMirrorName: cratesMirrorPort, actionsCacheName: actionsCachePort}
	for _, rule := range allow {
		app := rule.PodLabels["app"]
		if rule.NamespaceLabels["kubernetes.io/metadata.name"] != "arc-systems" || len(rule.Ports) != 1 || rule.Ports[0] != want[app] {
			t.Errorf("rule %+v", rule)
		}
	}
}

// The CA reaches the hooks ConfigMap from the Controller's output.
func TestThePoolsHooksCarryTheMirrorsCA(t *testing.T) {
	m := runPool(t, cachedPool())
	data := m.find(t, "kubernetes:core/v1:ConfigMap", "-hooks").inputs["data"].ObjectValue()
	if data[cratesMirrorCAFile].StringValue() != testCA {
		t.Fatalf("CA file %q", data[cratesMirrorCAFile].StringValue())
	}
	for _, f := range []resource.PropertyKey{cratesMirrorHookFile, actionsCacheHookFile, jobStartedHook} {
		if !data.HasValue(f) {
			t.Fatalf("hooks ConfigMap lacks %s", f)
		}
	}
}

func TestControllerCaches(t *testing.T) {
	m := runController(t, ControllerArgs{Namespace: sp("arc"), CratesMirror: &CratesMirror{}, ActionsCache: &ActionsCache{Size: sp("40Gi"), TTL: sp("720h")}})

	for typ, n := range map[string]int{"tls:index/privateKey:PrivateKey": 2, "tls:index/selfSignedCert:SelfSignedCert": 1, "tls:index/certRequest:CertRequest": 1, "tls:index/locallySignedCert:LocallySignedCert": 1} {
		if m.count(typ) != n {
			t.Errorf("%d %s, want %d", m.count(typ), typ, n)
		}
	}
	ca := m.find(t, "tls:index/selfSignedCert:SelfSignedCert", "-crates-mirror-ca")
	if !ca.inputs["isCaCertificate"].BoolValue() {
		t.Fatal("the CA is not a CA")
	}
	csr := m.find(t, "tls:index/certRequest:CertRequest", "-crates-mirror-server")
	// The fully qualified name jobs use, and the shorter ones; v0.7.0's order, so a deploy does not
	// replace the certificate.
	if got := toStrings(csr.inputs["dnsNames"].Mappable().([]any)); strings.Join(got, " ") != "crates-mirror.arc.svc crates-mirror.arc.svc.cluster.local crates-mirror.arc" {
		t.Fatalf("certificate names %q", got)
	}
	secret := m.find(t, "kubernetes:core/v1:Secret", "-crates-mirror-tls")
	if secret.inputs["type"].StringValue() != "kubernetes.io/tls" || !secret.deleteBeforeReplace {
		t.Fatalf("TLS secret %v", secret.inputs)
	}
	nginx := m.find(t, "kubernetes:apps/v1:Deployment", "-"+cratesMirrorName)
	spec := nginx.inputs["spec"].ObjectValue()
	if spec["strategy"].ObjectValue()["type"].StringValue() != "Recreate" {
		t.Fatal("the cache volume is ReadWriteOnce")
	}
	svc := m.find(t, "kubernetes:core/v1:Service", "-"+cratesMirrorName)
	if port := svc.inputs["spec"].ObjectValue()["ports"].ArrayValue()[0].ObjectValue(); port["port"].NumberValue() != 443 || port["targetPort"].NumberValue() != cratesMirrorPort {
		t.Fatalf("mirror Service port %v", port)
	}

	server := m.find(t, "kubernetes:apps/v1:Deployment", "-"+actionsCacheName)
	container := server.inputs["spec"].ObjectValue()["template"].ObjectValue()["spec"].ObjectValue()["containers"].ArrayValue()[0].ObjectValue()
	got := map[string]string{}
	for _, e := range container["env"].ArrayValue() {
		got[e.ObjectValue()["name"].StringValue()] = e.ObjectValue()["value"].StringValue()
	}
	for k, v := range map[string]string{
		"API_BASE_URL":                  "http://actions-cache.arc.svc.cluster.local",
		"CACHE_MAX_SIZE_BYTES":          "38654705664",
		"CACHE_CLEANUP_OLDER_THAN_DAYS": "30",
		// What keeps one repository out of another's caches.
		"SKIP_TOKEN_VALIDATION":   "false",
		"ENABLE_DIRECT_DOWNLOADS": "false",
	} {
		if got[k] != v {
			t.Errorf("%s=%q, want %q", k, got[k], v)
		}
	}
	if container["image"].StringValue() != DefaultActionsCacheImage {
		t.Fatalf("image %v", container["image"])
	}
	svc = m.find(t, "kubernetes:core/v1:Service", "-"+actionsCacheName)
	if port := svc.inputs["spec"].ObjectValue()["ports"].ArrayValue()[0].ObjectValue(); port["port"].NumberValue() != 80 || port["targetPort"].NumberValue() != actionsCachePort {
		t.Fatalf("cache Service port %v", port)
	}
}

func TestAControllerWithoutCachesCreatesNone(t *testing.T) {
	m := runController(t, ControllerArgs{})
	for _, r := range m.all {
		if strings.HasPrefix(r.typ, "tls:") || strings.Contains(r.name, cratesMirrorName) || strings.Contains(r.name, actionsCacheName) {
			t.Fatalf("%s %s without a cache", r.typ, r.name)
		}
	}
}

// Every URL a job gets names its Service fully, so it resolves without search domains: runner pods
// use ndots:1, and musl does not fall back to the search domains for a dotted name.
func TestTheCachesURLsUseTheFullyQualifiedName(t *testing.T) {
	for _, domain := range []string{"", "k8s.example"} {
		a := cachedPool()
		a.RegistryMirror = &PoolRegistryMirror{}
		want := "cluster.local"
		if domain != "" {
			a.ClusterDomain = sp(domain)
			want = domain
		}
		if err := checkPool(a); err != nil {
			t.Fatal(err)
		}
		files, err := poolHookFiles(PoolHook{}, poolHookSteps(a))
		if err != nil {
			t.Fatal(err)
		}
		crates, cache := "crates-mirror.arc-systems.svc."+want, "actions-cache.arc-systems.svc."+want
		for file, lines := range map[string][]string{
			cratesMirrorHookFile: {"host=" + crates + "\n", "url=https://" + crates + "\n", `getent ahosts "$host."`},
			actionsCacheHookFile: {"host=" + cache + "\n", "url=http://" + cache + "/\n", `getent ahosts "$host."`},
		} {
			for _, line := range lines {
				if !strings.Contains(files[file], line) {
					t.Errorf("%s (domain %q) lacks %q:\n%s", file, domain, line, files[file])
				}
			}
		}
		conf := podmanFiles(a.RegistryMirror, clusterDomainOf(a.ClusterDomain))[registryMirrorFile]
		if !strings.Contains(conf, `location = "registry-mirror-docker-io.arc-systems.svc.`+want+`:5000"`) || strings.Contains(conf, `.svc:`) {
			t.Errorf("registry mirror (domain %q):\n%s", domain, conf)
		}
		if names := cratesMirrorDNSNames("arc-systems", want); names[1] != crates || names[0] != "crates-mirror.arc-systems.svc" || names[2] != "crates-mirror.arc-systems" {
			t.Errorf("certificate names %q", names)
		}
		if env := actionsCacheEnv("arc-systems", want, actionsCacheSettings{}); env["API_BASE_URL"] != "http://"+cache {
			t.Errorf("API_BASE_URL %q", env["API_BASE_URL"])
		}
	}
}

func TestTheControllerTakesItsClusterDomain(t *testing.T) {
	m := runController(t, ControllerArgs{ClusterDomain: sp("k8s.example"), CratesMirror: &CratesMirror{}, ActionsCache: &ActionsCache{}})
	csr := m.find(t, "tls:index/certRequest:CertRequest", "-crates-mirror-server")
	if got := toStrings(csr.inputs["dnsNames"].Mappable().([]any)); got[1] != "crates-mirror.arc-systems.svc.k8s.example" {
		t.Fatalf("certificate names %q", got)
	}
	container := m.find(t, "kubernetes:apps/v1:Deployment", "-"+actionsCacheName).inputs["spec"].ObjectValue()["template"].ObjectValue()["spec"].ObjectValue()["containers"].ArrayValue()[0].ObjectValue()
	for _, e := range container["env"].ArrayValue() {
		if e.ObjectValue()["name"].StringValue() == "API_BASE_URL" && e.ObjectValue()["value"].StringValue() != "http://actions-cache.arc-systems.svc.k8s.example" {
			t.Fatalf("API_BASE_URL %v", e.ObjectValue()["value"])
		}
	}
}

func TestABadClusterDomainIsRefused(t *testing.T) {
	for _, d := range []string{"cluster.local.", ".cluster.local", "Cluster.Local", "a..b", "-x.local", "x_y"} {
		a := withApp(basePool())
		a.ClusterDomain = sp(d)
		if err := checkPool(a); err == nil || !strings.Contains(err.Error(), "clusterDomain") {
			t.Errorf("pool clusterDomain %q: %v", d, err)
		}
		if err := checkClusterDomain(sp(d)); err == nil {
			t.Errorf("clusterDomain %q accepted", d)
		}
	}
	for _, d := range []string{"cluster.local", "k8s.example.com", "local"} {
		if err := checkClusterDomain(sp(d)); err != nil {
			t.Error(err)
		}
	}
}
