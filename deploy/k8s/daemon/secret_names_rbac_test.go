package daemon

import (
	"bytes"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/steveyegge/gastown/internal/manifestdata"
)

// bulkSecretVerbs returns the verbs of the named-Secrets grant that read
// Secrets in bulk: list and watch return the data, while the deployer's
// preflight needs the names only.
func bulkSecretVerbs(m Manifests) []string {
	var verbs []string
	for _, rule := range m.SecretNamesRole.Rules {
		for _, verb := range rule.Verbs {
			if verb == "list" || verb == "watch" {
				verbs = append(verbs, verb)
			}
		}
	}
	return verbs
}

// TestSecretNamesSortsAndDeduplicates holds the list the grant is built from,
// including the duplicate case validateSecrets refuses to let Build render.
func TestSecretNamesSortsAndDeduplicates(t *testing.T) {
	t.Parallel()
	secrets := []Secret{
		{Metadata: ObjectMeta{Name: "daemon-b"}},
		{Metadata: ObjectMeta{Name: "daemon-a"}},
		{Metadata: ObjectMeta{Name: "daemon-b"}},
	}
	if got, want := secretNames(secrets), []string{"daemon-a", "daemon-b"}; !slices.Equal(got, want) {
		t.Errorf("secretNames = %q, want the sorted names without the repeat %q", got, want)
	}
	if got := secretNames(nil); len(got) != 0 {
		t.Errorf("secretNames of no Secrets = %q, want none", got)
	}
}

// TestRenderSecretNamesRoleGolden holds the grant a live render writes: one Role
// naming exactly the render's Secrets, sorted, with the get verb alone, and one
// binding of that Role to the gt-deployers group. Run:
// go test ./deploy/k8s/daemon -run TestRenderSecretNamesRoleGolden
func TestRenderSecretNamesRoleGolden(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))

	role := m.SecretNamesRole
	if role.Kind != "Role" || role.Metadata.Name != SecretNamesRole || role.Metadata.Namespace != DefaultNamespace {
		t.Fatalf("the grant is a %s %q in %q, want a Role %q in %q",
			role.Kind, role.Metadata.Name, role.Metadata.Namespace, SecretNamesRole, DefaultNamespace)
	}
	if len(role.Rules) != 1 {
		t.Fatalf("the Role carries %d rules, want one", len(role.Rules))
	}
	rule := role.Rules[0]
	if want := []string{""}; !slices.Equal(rule.APIGroups, want) {
		t.Errorf("the rule's apiGroups = %q, want %q (the core API group)", rule.APIGroups, want)
	}
	if want := []string{"secrets"}; !slices.Equal(rule.Resources, want) {
		t.Errorf("the rule's resources = %q, want %q", rule.Resources, want)
	}
	if want := []string{"get"}; !slices.Equal(rule.Verbs, want) {
		t.Errorf("the rule's verbs = %q, want %q", rule.Verbs, want)
	}
	if bulk := bulkSecretVerbs(m); len(bulk) != 0 {
		t.Errorf("the rule carries the bulk verbs %q, want only get", bulk)
	}
	// The literal names are the goldenValues render's Secrets, sorted, as the
	// role golden records them.
	wantNames := []string{
		"daemon-dolt-archive.key",
		"daemon-forgejo-landing.env",
		"daemon-forgejo-viewer.env",
		"daemon-jev.env",
		"daemon-ledger-reader.dsn",
		"daemon-om-daemon-token",
		"daemon-om-daemon-token.meta",
		"daemon-openshell",
		"daemon-people-eater-token",
		"daemon-promote-agentlab.key",
		"daemon-promote-beads.key",
		"daemon-promote-beaver.key",
		"daemon-promote-devops.key",
		"daemon-promote-fractals.key",
		"daemon-promote-gastown.key",
		"daemon-promote-hm.key",
		"daemon-promote-mango.key",
		"daemon-promote-om.key",
		"daemon-promote-toolbox.key",
		"gt-cloud-check-gcp",
	}
	if !slices.Equal(rule.ResourceNames, wantNames) {
		t.Errorf("the rule names %q, want the render's Secrets sorted %q", rule.ResourceNames, wantNames)
	}
	// The static sweep runner's Secret belongs to gt-sweeps, not this render.
	if slices.Contains(rule.ResourceNames, "sweep-runner-token") {
		t.Errorf("the rule names the static sweep-runner-token, want the render's Secrets alone")
	}

	binding := m.SecretNamesBinding
	if binding.Kind != "RoleBinding" || binding.Metadata.Namespace != DefaultNamespace {
		t.Fatalf("the grant is a %s %q in %q, want a RoleBinding in %q",
			binding.Kind, binding.Metadata.Name, binding.Metadata.Namespace, DefaultNamespace)
	}
	if want := (RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: SecretNamesRole}); binding.RoleRef != want {
		t.Errorf("the binding's roleRef = %+v, want %+v", binding.RoleRef, want)
	}
	if want := []Subject{{Kind: "Group", Name: DeployerGroup}}; !slices.Equal(binding.Subjects, want) {
		t.Errorf("the binding's subjects = %+v, want the %q group alone", binding.Subjects, DeployerGroup)
	}

	dir := filepath.Join(packageDir(t), "testdata")
	compareGolden(t, dir, "role-deployer-secret-names.yaml", document(t, role))
	compareGolden(t, dir, "rolebinding-deployer-secret-names.yaml", document(t, binding))
}

// grantedSecretName reports whether any rule of the grant names the Secret.
func grantedSecretName(m Manifests, name string) bool {
	for _, rule := range m.SecretNamesRole.Rules {
		if slices.Contains(rule.ResourceNames, name) {
			return true
		}
	}
	return false
}

// TestSecretNamesCoverGatewayMounts fails when a rendered Deployment's Secret is not granted.
func TestSecretNamesCoverGatewayMounts(t *testing.T) {
	t.Parallel()
	v := bdGatewayDashboardValues(t)
	v.BdGatewayImage, v.BdGatewayTokenSecret = testBdGatewayImage, testBdGatewayTokenSecret
	v.BdGatewayDoltCredentialSecret, v.DaemonBdGatewayURL = testBdGatewayDoltCredentialSecret, testBdGatewayURL
	m := mustBuild(t, v)
	for _, d := range []Deployment{m.Deployment, m.DashboardDeployment, m.TrackerDeployment, m.BdGatewayDeployment} {
		for _, vol := range d.Spec.Template.Spec.Volumes {
			if vol.Secret != nil && !grantedSecretName(m, vol.Secret.SecretName) {
				t.Errorf("a rendered Deployment mounts the Secret %q, which the grant does not name", vol.Secret.SecretName)
			}
		}
		for _, cs := range [][]Container{d.Spec.Template.Spec.InitContainers, d.Spec.Template.Spec.Containers} {
			for _, c := range cs {
				for _, e := range c.Env {
					if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && !grantedSecretName(m, e.ValueFrom.SecretKeyRef.Name) {
						t.Errorf("a rendered container mounts the Secret %q as an environment value, which the grant does not name", e.ValueFrom.SecretKeyRef.Name)
					}
				}
			}
		}
	}
}

// TestSecretNamesWithoutGatewayAddsNone holds that a render without the gateway adds none.
func TestSecretNamesWithoutGatewayAddsNone(t *testing.T) {
	t.Parallel()
	m := mustBuild(t, goldenValues(t))
	for _, name := range []string{testBdGatewayTokenSecret, testBdGatewayDoltCredentialSecret, BdGatewayDashboardSecretName, BdGatewayDaemonSecretName} {
		if grantedSecretName(m, name) {
			t.Errorf("a render without the gateway names the bd-gateway Secret %q", name)
		}
	}
}

// TestSecretNamesPeopleEater holds the deployer-secret-names Role naming the people-eater Secret only when Values.PeopleEaterSecret is set.
func TestSecretNamesPeopleEater(t *testing.T) {
	t.Parallel()
	base := mustBuild(t, goldenValues(t)).SecretNamesRole
	want := append(slices.Clone(base.Rules[0].ResourceNames), "people-eater")
	slices.Sort(want)
	for secret, wantNames := range map[string][]string{"people-eater": want, "": base.Rules[0].ResourceNames} {
		t.Run("PeopleEaterSecret="+secret, func(t *testing.T) {
			t.Parallel()
			v := goldenValues(t)
			v.PeopleEaterSecret = secret
			if got := mustBuild(t, v).SecretNamesRole; !slices.Equal(got.Rules[0].ResourceNames, wantNames) || secret == "" && !bytes.Equal(document(t, got), document(t, base)) {
				t.Errorf("PeopleEaterSecret %q: role = %+v, want resourceNames %q", secret, got, wantNames)
			}
		})
	}
}

// TestSecretNamesBdGatewayNames holds that a value names its Secret only when rendered.
func TestSecretNamesBdGatewayNames(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		set  func(*Values)
		want []string
	}{
		{"a token with no gateway image names none", func(v *Values) { v.BdGatewayTokenSecret = testBdGatewayTokenSecret }, nil},
		{"an empty Dolt credential adds no name", func(v *Values) {
			v.BdGatewayImage, v.BdGatewayTokenSecret = testBdGatewayImage, testBdGatewayTokenSecret
		}, []string{testBdGatewayTokenSecret}},
		{"a dashboard URL without the dashboard names none", func(v *Values) { v.BdGatewayURL = testBdGatewayURL }, nil},
		{"a dashboard with no gateway URL names none", func(v *Values) { v.Dashboard = true }, nil},
		{"the daemon alone names its token", func(v *Values) { v.DaemonBdGatewayURL = testBdGatewayURL }, []string{BdGatewayDaemonSecretName}},
		{"the dashboard and the daemon name their tokens", func(v *Values) {
			v.Dashboard, v.BdGatewayURL, v.DaemonBdGatewayURL = true, testBdGatewayURL, testBdGatewayURL
		}, []string{BdGatewayDashboardSecretName, BdGatewayDaemonSecretName}},
	}
	for _, tc := range tests {
		var v Values
		tc.set(&v)
		if got := bdGatewaySecretNames(v); !slices.Equal(got, tc.want) {
			t.Errorf("%s: bdGatewaySecretNames = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestRenderSecretNamesRoleRefusals holds what the grant never does: a render
// with no Secrets writes neither object, and a bulk verb fails the test whether
// the build or a later edit put it there. Run:
// go test ./deploy/k8s/daemon -run TestRenderSecretNamesRoleRefusals
func TestRenderSecretNamesRoleRefusals(t *testing.T) {
	t.Parallel()

	t.Run("a render with no Secrets writes neither object", func(t *testing.T) {
		t.Parallel()
		// A rehearsal renders only the entries rehearsalSecrets names, so a list
		// holding another entry leaves the render with no Secret at all.
		v := Values{
			Image:     testImage,
			Rehearsal: true,
			Namespace: "gt-rehearsal",
			Secrets:   []manifestdata.SecretFile{{Name: ForgeTokenFile}},
			CPU:       "2",
			Memory:    "4Gi",
		}
		m := mustBuild(t, v)
		if len(m.Secrets) != 0 {
			t.Fatalf("the render holds %d Secrets, want none", len(m.Secrets))
		}
		if m.SecretNamesRole.Kind != "" || m.SecretNamesBinding.Kind != "" {
			t.Errorf("the render holds %q and %q, want neither", m.SecretNamesRole.Kind, m.SecretNamesBinding.Kind)
		}
		var out bytes.Buffer
		if err := Render(&out, m); err != nil {
			t.Fatalf("Render: %v", err)
		}
		dec := yaml.NewDecoder(&out)
		for {
			var doc struct {
				Kind     string `yaml:"kind"`
				Metadata struct {
					Name string `yaml:"name"`
				} `yaml:"metadata"`
			}
			err := dec.Decode(&doc)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("decoding the stream: %v", err)
			}
			if doc.Kind == "Role" || doc.Kind == "RoleBinding" {
				t.Errorf("a render with no Secrets writes the %s %q", doc.Kind, doc.Metadata.Name)
			}
		}
	})

	t.Run("list or watch fails the test", func(t *testing.T) {
		t.Parallel()
		m := mustBuild(t, goldenValues(t))
		if bulk := bulkSecretVerbs(m); len(bulk) != 0 {
			t.Fatalf("the built grant carries the bulk verbs %q, want only get", bulk)
		}
		for _, verb := range []string{"list", "watch"} {
			planted := m
			planted.SecretNamesRole.Rules = []PolicyRule{{
				APIGroups:     []string{""},
				Resources:     []string{"secrets"},
				Verbs:         []string{"get", verb},
				ResourceNames: m.SecretNamesRole.Rules[0].ResourceNames,
			}}
			if got := bulkSecretVerbs(planted); !slices.Contains(got, verb) {
				t.Errorf("a rule carrying %q is not refused (the guard reports %q)", verb, got)
			}
		}
	})
}
