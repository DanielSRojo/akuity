package v1alpha1_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/danielsrojo/akuity/api/v1alpha1"
)

var k8sClient client.Client

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	env := &envtest.Environment{
		CRDDirectoryPaths: []string{filepath.Join("..", "..", "config", "crd", "bases")},
	}
	cfg, err := env.Start()
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to start envtest: %v\n", err)
		return 1
	}

	defer func() {
		if err := env.Stop(); err != nil {
			fmt.Fprintf(os.Stderr, "failed to stop envtest: %v\n", err)
		}
	}()

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		fmt.Fprintf(os.Stderr, "failed to build scheme: %v\n", err)
		return 1
	}

	k8sClient, err = client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		fmt.Fprintf(os.Stderr, "failed to create client: %v\n", err)
		return 1
	}

	return m.Run()
}

func TestListNamespaceClasses(t *testing.T) {
	var classes v1alpha1.NamespaceClassList
	if err := k8sClient.List(t.Context(), &classes); err != nil {
		t.Fatalf("list NamespaceClasses: %v", err)
	}
	if len(classes.Items) != 0 {
		t.Errorf("got %d NamespaceClasses in a fresh cluster, want 0", len(classes.Items))
	}
}

func TestValidClassIsAccepted(t *testing.T) {
	class := newClass("valid-class", `{
		"apiVersion": "v1",
		"kind": "ServiceAccount",
		"metadata": {"name": "deployer"}
	}`)

	createClass(t, class)

	var stored v1alpha1.NamespaceClass
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(class), &stored); err != nil {
		t.Fatalf("get NamespaceClass: %v", err)
	}
	if len(stored.Spec.Resources) != 1 {
		t.Errorf("got %d resources, want 1", len(stored.Spec.Resources))
	}
}

func TestEntryWithoutNameIsRejected(t *testing.T) {
	class := newClass("missing-name", `{
		"apiVersion": "v1",
		"kind": "ServiceAccount",
		"metadata": {}
	}`)

	err := k8sClient.Create(t.Context(), class)

	if !apierrors.IsInvalid(err) {
		t.Fatalf("got error %v, want an Invalid error", err)
	}
	want := "each resource must have a non-empty metadata.name"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("got error %q, want it to contain %q", err, want)
	}
}

func TestEntryWithoutMetadataIsRejected(t *testing.T) {
	class := newClass("missing-metadata", `{
		"apiVersion": "v1",
		"kind": "ServiceAccount"
	}`)

	err := k8sClient.Create(t.Context(), class)

	if !apierrors.IsInvalid(err) {
		t.Fatalf("got error %v, want an Invalid error", err)
	}
	want := "each resource must have a non-empty metadata.name"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("got error %q, want it to contain %q", err, want)
	}
}

func TestClassAcceptsAtMost35Entries(t *testing.T) {
	entries := make([]string, 36)
	for i := range entries {
		entries[i] = fmt.Sprintf(`{"apiVersion": "v1", "kind": "ServiceAccount", "metadata": {"name": "sa-%d"}}`, i)
	}

	createClass(t, newClass("max-entries", entries[:35]...))
	err := k8sClient.Create(t.Context(), newClass("too-many-entries", entries...))

	if !apierrors.IsInvalid(err) {
		t.Fatalf("got error %v, want an Invalid error", err)
	}
	want := "must have at most 35 items"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("got error %q, want it to contain %q", err, want)
	}
}

func TestEntryFieldsAreNotPruned(t *testing.T) {
	entry := `{
		"apiVersion": "networking.k8s.io/v1",
		"kind": "NetworkPolicy",
		"metadata": {"name": "allow-vpn", "labels": {"tier": "network"}},
		"spec": {
			"podSelector": {},
			"policyTypes": ["Ingress"],
			"ingress": [{"from": [{"ipBlock": {"cidr": "10.0.0.0/8"}}]}]
		}
	}`
	class := newClass("unpruned-entry", entry)

	createClass(t, class)

	var stored v1alpha1.NamespaceClass
	if err := k8sClient.Get(t.Context(), client.ObjectKeyFromObject(class), &stored); err != nil {
		t.Fatalf("get NamespaceClass: %v", err)
	}
	if len(stored.Spec.Resources) != 1 {
		t.Fatalf("got %d resources, want 1", len(stored.Spec.Resources))
	}
	got, want := decode(t, stored.Spec.Resources[0].Raw), decode(t, []byte(entry))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stored entry differs\ngot:  %v\nwant: %v", got, want)
	}
}

func newClass(name string, entries ...string) *v1alpha1.NamespaceClass {
	class := &v1alpha1.NamespaceClass{ObjectMeta: metav1.ObjectMeta{Name: name}}
	for _, entry := range entries {
		class.Spec.Resources = append(class.Spec.Resources, runtime.RawExtension{Raw: []byte(entry)})
	}
	return class
}

func createClass(t *testing.T, class *v1alpha1.NamespaceClass) {
	t.Helper()
	if err := k8sClient.Create(t.Context(), class); err != nil {
		t.Fatalf("create NamespaceClass: %v", err)
	}
	t.Cleanup(func() {
		if err := k8sClient.Delete(context.Background(), class); err != nil {
			t.Errorf("delete NamespaceClass: %v", err)
		}
	})
}

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("decode entry: %v", err)
	}
	return object
}
