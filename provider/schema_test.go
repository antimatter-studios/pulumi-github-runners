package pipelinerunners

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/blang/semver"
	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi-go-provider/integration"
	"github.com/pulumi/pulumi/pkg/v3/codegen/schema"
)

// The plugin's schema is what the TypeScript SDK is generated from, so it has to build, name the
// package as consumers import it, and carry every resource token.
func TestSchemaNamesThePackageAndItsResources(t *testing.T) {
	server, err := integration.NewServer(context.Background(), Name, semver.MustParse("0.0.0"), integration.WithProvider(providerWith("http://unused")))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.GetSchema(p.GetSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	// Compared without whitespace: the server returns the schema compact, the CLI pretty-prints it.
	compact := strings.Join(strings.Fields(resp.Schema), "")
	for _, want := range []string{
		`"name":"pipeline-runners"`,
		`"packageName":"@antimatter-studios/pipeline-runners"`,
		`"pipeline-runners:index:ForkPrApproval"`,
	} {
		if !strings.Contains(compact, want) {
			t.Errorf("schema lacks %s", want)
		}
	}

	var spec schema.PackageSpec
	if err := json.Unmarshal([]byte(resp.Schema), &spec); err != nil {
		t.Fatal(err)
	}
	agent := spec.Resources["pipeline-runners:index:GateAgent"]
	for _, name := range []string{"cluster", "token", "image", "runnerNamespaces", "imagePull"} {
		if !slices.Contains(agent.RequiredInputs, name) {
			t.Errorf("GateAgent schema must require %s", name)
		}
	}
	pull := spec.Types[strings.TrimPrefix(agent.InputProperties["imagePull"].Ref, "#/types/")]
	if !agent.InputProperties["token"].Secret || !pull.Properties["password"].Secret {
		t.Error("GateAgent schema must mark the token and image pull password as secret")
	}
	if agent.Properties["claimUrl"].Type != "string" {
		t.Error("GateAgent schema must expose a string claimUrl")
	}
	gitea := spec.Resources["pipeline-runners:index:GiteaRunnerPool"]
	required := slices.Clone(gitea.RequiredInputs)
	slices.Sort(required)
	if want := []string{"instanceUrl", "poolId", "registrationToken", "scope"}; !slices.Equal(required, want) {
		t.Errorf("GiteaRunnerPool requires %v, want %v", required, want)
	}
	if !gitea.InputProperties["registrationToken"].Secret {
		t.Error("GiteaRunnerPool schema must mark the registration token as secret")
	}
	for name, kind := range map[string]string{"scope": "string", "owner": "string", "repo": "string", "capacity": "integer", "containerOptions": "string", "topologySpread": "boolean", "automountServiceAccountToken": "boolean", "serviceAccountName": "string"} {
		if gitea.InputProperties[name].Type != kind {
			t.Errorf("GiteaRunnerPool input %s has type %q, want %s", name, gitea.InputProperties[name].Type, kind)
		}
	}
	for _, name := range []string{"namespace", "statefulSetName", "registrationTokenEndpoint"} {
		if gitea.Properties[name].Type != "string" {
			t.Errorf("GiteaRunnerPool schema must expose a string %s", name)
		}
	}
	// Newer options are optional: a stack that does not set them keeps working.
	pool := spec.Resources["pipeline-runners:index:GithubRunnerPool"]
	for resource, inputs := range map[string][]string{"GithubRunnerController": {"createNamespace"}, "GithubRunnerPool": {"slots", "gateClaim", "maxRunnersAgent"}, "GateAgent": {"manageSlots", "manageMaxRunners"}} {
		r := spec.Resources["pipeline-runners:index:"+resource]
		for _, name := range inputs {
			if _, ok := r.InputProperties[name]; !ok || slices.Contains(r.RequiredInputs, name) {
				t.Errorf("%s schema must offer %s as an optional input", resource, name)
			}
		}
	}
	if got := spec.Resources["pipeline-runners:index:GithubRunnerController"].InputProperties["createNamespace"].Type; got != "boolean" {
		t.Errorf("Controller createNamespace schema type = %q", got)
	}
	// Monitoring is opt-in too.
	controller := spec.Resources["pipeline-runners:index:GithubRunnerController"]
	for name, r := range map[string]schema.ResourceSpec{"monitoring": controller, "listenerScrapeAnnotations": pool} {
		if _, ok := r.InputProperties[name]; !ok || slices.Contains(r.RequiredInputs, name) {
			t.Errorf("schema must offer %s as an optional input", name)
		}
	}
	monitoring := spec.Types[strings.TrimPrefix(controller.InputProperties["monitoring"].Ref, "#/types/")]
	if len(monitoring.Required) != 0 {
		t.Errorf("every monitoring option must be optional: %v", monitoring.Required)
	}
	for _, name := range []string{"podMonitor", "alerts", "dashboard", "networkPolicy", "scrapeAnnotations"} {
		if _, ok := monitoring.Properties[name]; !ok {
			t.Errorf("Controller monitoring lacks %s", name)
		}
	}
	slots := spec.Types[strings.TrimPrefix(pool.InputProperties["slots"].Ref, "#/types/")]
	if len(slots.Required) != 0 || slots.Properties["enabled"].Type != "boolean" || slots.Properties["resourceName"].Type != "string" {
		t.Errorf("Pool slots type = %+v", slots)
	}
	claim := spec.Types[strings.TrimPrefix(pool.InputProperties["gateClaim"].Ref, "#/types/")]
	if len(claim.Required) != 0 || claim.Properties["url"].Type != "string" || claim.Properties["agentNamespace"].Type != "string" {
		t.Errorf("Pool gateClaim type = %+v", claim)
	}
}

func TestSchemaOffersPriorityAndResourcesForControllerAndListeners(t *testing.T) {
	server, err := integration.NewServer(context.Background(), Name, semver.MustParse("0.0.0"), integration.WithProvider(providerWith("http://unused")))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.GetSchema(p.GetSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var spec schema.PackageSpec
	if err := json.Unmarshal([]byte(resp.Schema), &spec); err != nil {
		t.Fatal(err)
	}
	for resource, inputs := range map[string][2]string{
		"GithubRunnerController": {"priorityClassName", "resources"},
		"GithubRunnerPool":       {"listenerPriorityClassName", "listenerResources"},
	} {
		r := spec.Resources["pipeline-runners:index:"+resource]
		for _, name := range inputs {
			if _, ok := r.InputProperties[name]; !ok || slices.Contains(r.RequiredInputs, name) {
				t.Errorf("%s schema must offer %s as an optional input", resource, name)
			}
		}
		resources := spec.Types[strings.TrimPrefix(r.InputProperties[inputs[1]].Ref, "#/types/")]
		if len(resources.Required) != 0 {
			t.Errorf("%s %s requires %v", resource, inputs[1], resources.Required)
		}
		for _, field := range []string{"cpuRequest", "memoryRequest", "cpuLimit", "memoryLimit"} {
			if resources.Properties[field].Type != "string" {
				t.Errorf("%s %s lacks %s", resource, inputs[1], field)
			}
		}
	}
}

// No component input may be called `id` or `urn`: Pulumi reserves both on every resource and strips
// them from a component's inputs, so the component sees them empty. A Pool declared with `id` failed
// every real preview with `pool id "" must be a DNS-safe name`, while every unit test passed.
func TestNoComponentInputUsesAReservedName(t *testing.T) {
	server, err := integration.NewServer(context.Background(), Name, semver.MustParse("0.0.0"), integration.WithProvider(providerWith("http://unused")))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := server.GetSchema(p.GetSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Resources map[string]struct {
			IsComponent     bool                       `json:"isComponent"`
			InputProperties map[string]json.RawMessage `json:"inputProperties"`
		} `json:"resources"`
	}
	if err := json.Unmarshal([]byte(resp.Schema), &schema); err != nil {
		t.Fatal(err)
	}
	if _, ok := schema.Resources["pipeline-runners:index:GithubRunnerPool"].InputProperties["poolId"]; !ok {
		t.Fatal("Pool has no poolId input")
	}
	for _, component := range []string{"GithubRunnerController", "GithubRunnerPool", "GateAgent", "GiteaRunnerPool"} {
		if r, ok := schema.Resources["pipeline-runners:index:"+component]; !ok || !r.IsComponent {
			t.Fatalf("schema lacks the %s component, so this test would not cover it", component)
		}
	}
	for token, r := range schema.Resources {
		for _, reserved := range []string{"id", "urn"} {
			if _, ok := r.InputProperties[reserved]; ok {
				t.Errorf("%s has an input called %q, which Pulumi strips", token, reserved)
			}
		}
	}
}
