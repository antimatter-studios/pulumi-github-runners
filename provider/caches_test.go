package pipelinerunners

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf16"

	"github.com/BurntSushi/toml"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

func cachedPool() PoolArgs {
	a := withApp(basePool())
	a.CratesMirror = &PoolCratesMirror{}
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
	if !strings.Contains(files[cratesMirrorHookFile], "url=http://crates-mirror.arc-systems.svc.cluster.local\n") ||
		!strings.Contains(files[actionsCacheHookFile], "url=http://actions-cache.arc-systems.svc.cluster.local/\n") {
		t.Fatalf("hooks %v", files)
	}

	// Without the caches, their names are the pool's to use.
	if _, err := poolHookFiles(PoolHook{Files: map[string]string{cratesMirrorHookFile: "", actionsCacheHookFile: ""}}, hookSteps{}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{cratesMirrorHookFile, actionsCacheHookFile} {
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

// mirrorServer is a plain-HTTP server answering the mirror's config.json, and the count of requests
// it got.
func mirrorServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/index/config.json" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"dl":"x"}`))
	}))
	return server, &asked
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
}

func TestTheCratesMirrorHookWritesCargosConfigOnlyWhenTheMirrorAnswers(t *testing.T) {
	server, asked := mirrorServer(t)
	defer server.Close()
	work := filepath.Join(t.TempDir(), "_work")
	host := cratesMirrorHost("arc-systems", "cluster.local")
	if host != "crates-mirror.arc-systems.svc.cluster.local" {
		t.Fatalf("host %s", host)
	}
	hook := cratesMirrorHook("arc-systems", "cluster.local")
	replace := map[string]string{
		"url=http://" + host: "url=" + server.URL,
		cratesMirrorWorkDir:  work,
	}

	out, calls := runHook(t, hook, host+".", replace)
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
	if !strings.Contains(out, "cargo fetches crates.io through "+server.URL) {
		t.Fatalf("output %s", out)
	}

	// A name that resolves only through the search domains, as crates-mirror.arc-systems.svc did
	// in v0.7.0: curl on glibc reached the mirror, and cargo-semver-checks, a static musl binary,
	// failed with "Name does not resolve". cargo stays on crates.io, and curl is not asked.
	_ = os.RemoveAll(work)
	asked.Store(0)
	out, _ = runHook(t, hook, "nothing.", replace)
	if _, err := os.Stat(filepath.Join(work, ".cargo")); err == nil || asked.Load() != 0 ||
		!strings.Contains(out, host+". does not resolve without search domains; cargo uses crates.io itself") {
		t.Fatalf("a name musl cannot resolve got the job's cargo: %s", out)
	}

	server.Close()
	out, _ = runHook(t, hook, host+".", replace)
	if _, err := os.Stat(filepath.Join(work, ".cargo")); err == nil || !strings.Contains(out, "cargo uses crates.io itself") {
		t.Fatalf("a mirror that is down got the job's cargo: %s", out)
	}
}

// The mirror is plain HTTP: the hook writes cargo's source replacement and nothing about TLS, so
// cargo and every other tool in the job keep their own CA store. v0.7.1's CA bundle and http.cainfo
// did not reach a tool with compiled-in roots: cargo-semver-checks 0.50.0 failed with "invalid
// peer certificate: UnknownIssuer" (rust-fs-bcachefs run 46193715463).
func TestTheCratesMirrorHookWritesNoTLSOrCAMaterial(t *testing.T) {
	hook := cratesMirrorHook("arc-systems", "cluster.local")
	for _, word := range []string{"https://", "cainfo", "CAINFO", "cacert", "--insecure", "-k ", ".pem", "ca-bundle", "ca-certificates", "SSL_CERT", "GITHUB_ENV", "[http]"} {
		if strings.Contains(hook, word) {
			t.Errorf("the hook has %q:\n%s", word, hook)
		}
	}
	if !strings.Contains(hook, `registry = "sparse+$url/index/"`) || !strings.Contains(hook, "url=http://crates-mirror.arc-systems.svc.cluster.local\n") {
		t.Fatalf("the hook does not point cargo at the mirror over plain HTTP:\n%s", hook)
	}

	server, _ := mirrorServer(t)
	defer server.Close()
	work := filepath.Join(t.TempDir(), "_work")
	host := cratesMirrorHost("arc-systems", "cluster.local")
	githubEnv := filepath.Join(t.TempDir(), "github_env")
	runHook(t, hook, host+".", map[string]string{"url=http://" + host: "url=" + server.URL, cratesMirrorWorkDir: work}, "GITHUB_ENV="+githubEnv)

	// The one file the hook writes is cargo's config, and it holds only these two tables.
	var written []string
	_ = filepath.WalkDir(work, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(work, path)
			written = append(written, rel)
		}
		return nil
	})
	if strings.Join(written, " ") != filepath.Join(".cargo", "config.toml") {
		t.Fatalf("the hook wrote %q", written)
	}
	var conf map[string]any
	if _, err := toml.DecodeFile(filepath.Join(work, ".cargo", "config.toml"), &conf); err != nil {
		t.Fatal(err)
	}
	if len(conf) != 2 || conf["source"] == nil || conf["registry"] == nil {
		t.Fatalf("cargo config tables %v", conf)
	}
	if registry := conf["registry"].(map[string]any); len(registry) != 1 || registry["default"] != "crates-io" {
		t.Fatalf("[registry] %v", registry)
	}
	if _, err := os.Stat(githubEnv); err == nil {
		t.Fatal("the hook set the job's environment")
	}

	// Nor does the pool's hooks ConfigMap carry a certificate.
	data := runPool(t, cachedPool()).find(t, "kubernetes:core/v1:ConfigMap", "-hooks").inputs["data"].ObjectValue()
	for key, value := range data {
		if strings.HasSuffix(string(key), ".pem") || strings.Contains(value.StringValue(), "BEGIN CERTIFICATE") {
			t.Errorf("hooks ConfigMap file %s is TLS material", key)
		}
	}
}

func TestCratesMirrorNginxConf(t *testing.T) {
	s, err := checkCratesMirror(CratesMirror{Size: sp("10Gi"), TTL: sp("48h"), IndexTTL: sp("90s")})
	if err != nil {
		t.Fatal(err)
	}
	conf := cratesMirrorNginxConf(s, cratesMirrorURL("arc-systems", "cluster.local"))
	for _, want := range []string{
		"listen 8080;",
		"max_size=9663676416 inactive=172800s",
		"proxy_cache_valid 200 404 410 90s;",
		"server index.crates.io:443 resolve;", "server static.crates.io:443 resolve;",
		// Upstream, crates.io is still HTTPS, and checked.
		"proxy_ssl_verify on;",
		`{"dl":"http://crates-mirror.arc-systems.svc.cluster.local/crates/{crate}/{crate}-{version}.crate","api":"https://crates.io"}`,
		"resolver @RESOLVER@",
	} {
		if !strings.Contains(conf, want) {
			t.Errorf("nginx.conf lacks %q", want)
		}
	}
	// No TLS listener, and no certificate to serve.
	for _, unwanted := range []string{" ssl;", "ssl_certificate", "http2", "8443", "$scheme"} {
		if strings.Contains(conf, unwanted) {
			t.Errorf("nginx.conf has %q", unwanted)
		}
	}
}

// nginx itself accepts the config, when Docker can run its image.
func TestCratesMirrorNginxConfParses(t *testing.T) {
	if testing.Short() || exec.Command("docker", "info").Run() != nil {
		t.Skip("Docker is not available")
	}
	s, _ := checkCratesMirror(CratesMirror{})
	dir := t.TempDir()
	conf := strings.ReplaceAll(cratesMirrorNginxConf(s, cratesMirrorURL("arc-systems", "cluster.local")), "@RESOLVER@", "127.0.0.1")
	if err := os.WriteFile(filepath.Join(dir, "nginx.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("docker", "run", "--rm", "--user", "101",
		"-v", filepath.Join(dir, "nginx.conf")+":"+cratesMirrorConfigDir+"/nginx.conf:ro",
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
	a := withApp(basePool())
	a.CratesMirror = &PoolCratesMirror{Namespace: sp("Not_A_Namespace")}
	if err := checkPool(a); err == nil || !strings.Contains(err.Error(), "cratesMirror.namespace") {
		t.Errorf("%+v: %v", a.CratesMirror, err)
	}
	// v0.7's caCertificate is accepted, whatever it holds, and ignored.
	for _, m := range []*PoolCratesMirror{{}, {CACertificate: pulumi.String("v0.7's CA")}} {
		a := withApp(basePool())
		a.CratesMirror = m
		if err := checkPool(a); err != nil {
			t.Errorf("%+v: %v", m, err)
		}
	}
	a = withApp(basePool())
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
	if len(allow) != 3 {
		t.Fatalf("allow %+v", allow)
	}
	want := map[string]int{cratesMirrorName: 8080, actionsCacheName: actionsCachePort}
	for _, rule := range allow {
		app := rule.PodLabels["app"]
		if app == registryMirrorName {
			continue
		}
		if rule.NamespaceLabels["kubernetes.io/metadata.name"] != "arc-systems" || len(rule.Ports) != 1 || rule.Ports[0] != want[app] {
			t.Errorf("rule %+v", rule)
		}
	}
}

// A job picks the caches when it starts. Turning one off for the pool must not cut off the jobs
// already running with it, so the policy lets runners reach every cache's pods and ports whether or
// not the pool uses them: the same rules with and without, in the Controller's default namespace.
func TestThePoolsNetworkPolicyAlwaysLetsRunnersReachTheCaches(t *testing.T) {
	without := withApp(basePool())
	without.NetworkPolicy = &PoolNetworkPolicy{}
	with := cachedPool()
	with.NetworkPolicy = &PoolNetworkPolicy{}
	with.RegistryMirror = &PoolRegistryMirror{}
	if got, want := networkPolicySpec(poolNetworkPolicy(without)), networkPolicySpec(poolNetworkPolicy(with)); !reflect.DeepEqual(got, want) {
		t.Fatalf("without the caches %v\nwith them %v", got, want)
	}
	want := map[string][]int{registryMirrorName: nil, cratesMirrorName: {cratesMirrorPort}, actionsCacheName: {actionsCachePort}}
	allow := poolNetworkPolicy(without).Allow
	if len(allow) != len(want) {
		t.Fatalf("allow %+v", allow)
	}
	for _, rule := range allow {
		ports, ok := want[rule.PodLabels["app"]]
		if !ok || rule.NamespaceLabels["kubernetes.io/metadata.name"] != "arc-systems" || !reflect.DeepEqual(rule.Ports, ports) {
			t.Errorf("rule %+v", rule)
		}
		delete(want, rule.PodLabels["app"])
	}

	// And through NewPool, as deployed: a pool with no cache still gets the rules.
	m := runPool(t, without)
	policy := allStrings(resource.NewObjectProperty(m.find(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "-egress").inputs))
	for _, app := range []string{registryMirrorName, cratesMirrorName, actionsCacheName} {
		if !strings.Contains(policy, app) {
			t.Errorf("deployed policy has no rule for %s", app)
		}
	}
}

// The pool's hooks ConfigMap has the mirror's hook, and v0.7's caCertificate, still passed, changes
// nothing in it.
func TestThePoolsHooksIgnoreTheOldCACertificate(t *testing.T) {
	data := runPool(t, cachedPool()).find(t, "kubernetes:core/v1:ConfigMap", "-hooks").inputs["data"].ObjectValue()
	for _, f := range []resource.PropertyKey{cratesMirrorHookFile, actionsCacheHookFile, jobStartedHook} {
		if !data.HasValue(f) {
			t.Fatalf("hooks ConfigMap lacks %s", f)
		}
	}
	a := cachedPool()
	a.CratesMirror.CACertificate = pulumi.String("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n")
	old := runPool(t, a).find(t, "kubernetes:core/v1:ConfigMap", "-hooks").inputs["data"].ObjectValue()
	if len(old) != len(data) || old[cratesMirrorHookFile].StringValue() != data[cratesMirrorHookFile].StringValue() {
		t.Fatalf("caCertificate changed the hooks: %v", old)
	}
}

func TestControllerCaches(t *testing.T) {
	m := runController(t, ControllerArgs{Namespace: sp("arc"), CratesMirror: &CratesMirror{}, ActionsCache: &ActionsCache{Size: sp("40Gi"), TTL: sp("720h")}})

	// Plain HTTP: no certificate, key or Secret.
	for _, r := range m.all {
		if strings.HasPrefix(r.typ, "tls:") || r.typ == "kubernetes:core/v1:Secret" && strings.Contains(r.name, cratesMirrorName) {
			t.Errorf("%s %s", r.typ, r.name)
		}
	}
	config := m.find(t, "kubernetes:core/v1:ConfigMap", "-"+cratesMirrorName)
	if conf := config.inputs["data"].ObjectValue()["nginx.conf"].StringValue(); !strings.Contains(conf, `"dl":"http://crates-mirror.arc.svc.cluster.local/crates/`) {
		t.Fatalf("nginx.conf's config.json:\n%s", conf)
	}
	nginx := m.find(t, "kubernetes:apps/v1:Deployment", "-"+cratesMirrorName)
	spec := nginx.inputs["spec"].ObjectValue()
	if spec["strategy"].ObjectValue()["type"].StringValue() != "Recreate" {
		t.Fatal("the cache volume is ReadWriteOnce")
	}
	pod := spec["template"].ObjectValue()["spec"].ObjectValue()
	if volumes := pod["volumes"].ArrayValue(); len(volumes) != 3 {
		t.Fatalf("mirror volumes %v: cache, config and tmp", volumes)
	}
	nginxContainer := pod["containers"].ArrayValue()[0].ObjectValue()
	probe := nginxContainer["readinessProbe"].ObjectValue()["httpGet"].ObjectValue()
	if probe["scheme"].StringValue() != "HTTP" || probe["port"].NumberValue() != 8080 {
		t.Fatalf("mirror probe %v", probe)
	}
	svc := m.find(t, "kubernetes:core/v1:Service", "-"+cratesMirrorName)
	if port := svc.inputs["spec"].ObjectValue()["ports"].ArrayValue()[0].ObjectValue(); port["port"].NumberValue() != 80 || port["targetPort"].NumberValue() != 8080 || port["name"].StringValue() != "http" {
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
			cratesMirrorHookFile: {"host=" + crates + "\n", "url=http://" + crates + "\n", `getent ahosts "$host."`},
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
		if conf := cratesMirrorNginxConf(cratesMirrorSettings{}, cratesMirrorURL("arc-systems", want)); !strings.Contains(conf, `"dl":"http://`+crates+`/crates/`) {
			t.Errorf("config.json (domain %q):\n%s", domain, conf)
		}
		if env := actionsCacheEnv("arc-systems", want, actionsCacheSettings{}); env["API_BASE_URL"] != "http://"+cache {
			t.Errorf("API_BASE_URL %q", env["API_BASE_URL"])
		}
	}
}

func TestTheControllerTakesItsClusterDomain(t *testing.T) {
	m := runController(t, ControllerArgs{ClusterDomain: sp("k8s.example"), CratesMirror: &CratesMirror{}, ActionsCache: &ActionsCache{}})
	conf := m.find(t, "kubernetes:core/v1:ConfigMap", "-"+cratesMirrorName).inputs["data"].ObjectValue()["nginx.conf"].StringValue()
	if !strings.Contains(conf, `"dl":"http://crates-mirror.arc-systems.svc.k8s.example/crates/`) {
		t.Fatalf("nginx.conf's config.json:\n%s", conf)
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
