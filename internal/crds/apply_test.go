package crds

import (
	"context"
	"os"
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

const (
	v100 = "v1.0.0"
	v110 = "v1.1.0"
)

func crdWithVersion(v string) *apiextensionsv1.CustomResourceDefinition {
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if v != "" {
		crd.Annotations = map[string]string{VersionAnnotation: v}
	}
	return crd
}

func TestShouldApply(t *testing.T) {
	tests := []struct {
		name     string
		existing *apiextensionsv1.CustomResourceDefinition
		version  string
		want     bool
	}{
		{"missing", nil, v100, true},
		{"missing, development build", nil, "", true},
		{"development build over a release", crdWithVersion(v100), "", true},
		{"unversioned", crdWithVersion(""), v100, true},
		{"unparseable", crdWithVersion("latest"), v100, true},
		{"same release", crdWithVersion(v100), v100, true},
		{"upgrade", crdWithVersion(v100), v110, true},
		{"release after its candidate", crdWithVersion("v1.1.0-rc.1"), v110, true},
		{"downgrade", crdWithVersion(v110), v100, false},
		{"candidate after its release", crdWithVersion(v110), "v1.1.0-rc.1", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := shouldApply(tt.existing, tt.version)
			if got != tt.want {
				t.Fatalf("shouldApply = %v (%s), want %v", got, reason, tt.want)
			}
		})
	}
}

// managerRole reads the manager's generated ClusterRole.
func managerRole(t *testing.T) *rbacv1.ClusterRole {
	t.Helper()
	data, err := os.ReadFile("../../config/rbac/role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	role := &rbacv1.ClusterRole{}
	if err := yaml.Unmarshal(data, role); err != nil {
		t.Fatal(err)
	}
	return role
}

// The resourceNames in the RBAC marker are maintained by hand: a CRD missing
// from them would make Apply fail at startup.
func TestRBACCoversEmbeddedCRDs(t *testing.T) {
	crds, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, len(crds))
	for _, crd := range crds {
		want = append(want, crd.Name)
	}
	slices.Sort(want)

	var got []string
	for _, rule := range managerRole(t).Rules {
		if slices.Contains(rule.Resources, "customresourcedefinitions") {
			if len(rule.ResourceNames) == 0 {
				if !slices.Equal(rule.Verbs, []string{"create"}) {
					t.Errorf("unrestricted CRD verbs %v, want only create", rule.Verbs)
				}
				continue
			}
			got = append(got, rule.ResourceNames...)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("CRD resourceNames %v, want the embedded CRDs %v", got, want)
	}
}

// TestApplyAsManager applies the CRDs as a user with only the manager's
// ClusterRole, so it fails if the RBAC isn't enough.
func TestApplyAsManager(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set; run through make test")
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := apiextensionsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	env := &envtest.Environment{Scheme: scheme}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	ctx := context.Background()
	admin, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	role := managerRole(t)
	if err := admin.Create(ctx, role); err != nil {
		t.Fatal(err)
	}
	if err := admin.Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "manager"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: "manager"}},
	}); err != nil {
		t.Fatal(err)
	}
	user, err := env.AddUser(envtest.User{Name: "manager"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c, err := client.New(user.Config(), client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	crds, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	annotations := func() map[string]string {
		t.Helper()
		out := map[string]string{}
		for _, want := range crds {
			got := &apiextensionsv1.CustomResourceDefinition{}
			if err := admin.Get(ctx, client.ObjectKey{Name: want.Name}, got); err != nil {
				t.Fatal(err)
			}
			out[want.Name] = got.Annotations[VersionAnnotation]
		}
		return out
	}
	expect := func(step, version string) {
		t.Helper()
		for name, got := range annotations() {
			if got != version {
				t.Errorf("%s: %s has version %q, want %q", step, name, got, version)
			}
		}
	}

	steps := []struct{ name, apply, want string }{
		{"install", v100, v100},
		{"reapply", v100, v100},
		{"upgrade", v110, v110},
		{"old replica restarts", v100, v110},
		{"development build", "", ""},
		{"release after a development build", v100, v100},
	}
	for _, s := range steps {
		if err := Apply(ctx, c, s.apply); err != nil {
			t.Fatalf("%s: %v", s.name, err)
		}
		expect(s.name, s.want)
	}

	// Another CRD is out of the manager's reach.
	other := &apiextensionsv1.CustomResourceDefinition{}
	if err := c.Get(ctx, client.ObjectKey{Name: "widgets.example.com"}, other); !apierrors.IsForbidden(err) {
		t.Errorf("reading another CRD: %v, want forbidden", err)
	}
}
