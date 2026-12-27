package controller

import (
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const inventoryAnnotation = "namespaceclass.akuity.io/inventory"

var (
	configMapItem       = InventoryEntry{APIVersion: "v1", Kind: kindConfigMap, Name: "a"}
	serviceAccountItem  = InventoryEntry{APIVersion: "v1", Kind: "ServiceAccount", Name: "a"}
	deploymentItem      = InventoryEntry{APIVersion: "apps/v1", Kind: kindDeployment, Name: "a"}
	deploymentBetaItem  = InventoryEntry{APIVersion: "apps/v1beta1", Kind: kindDeployment, Name: "a"}
	otherDeploymentItem = InventoryEntry{APIVersion: "example.com/v1", Kind: kindDeployment, Name: "a"}
)

func items(entries ...InventoryEntry) []InventoryEntry {
	return entries
}

func TestInventoryDiff(t *testing.T) {
	tests := []struct {
		name      string
		previous  []InventoryEntry
		desired   []InventoryEntry
		wantUnion []InventoryEntry
		wantStale []InventoryEntry
	}{
		{
			name: "nothing before and nothing desired",
		},
		{
			name:      "add",
			desired:   items(configMapItem),
			wantUnion: items(configMapItem),
		},
		{
			name:      "keep",
			previous:  items(configMapItem),
			desired:   items(configMapItem),
			wantUnion: items(configMapItem),
		},
		{
			name:      "remove",
			previous:  items(configMapItem),
			wantUnion: items(configMapItem),
			wantStale: items(configMapItem),
		},
		{
			name:      "switch with a shared entry",
			previous:  items(configMapItem, serviceAccountItem),
			desired:   items(serviceAccountItem, deploymentItem),
			wantUnion: items(configMapItem, serviceAccountItem, deploymentItem),
			wantStale: items(configMapItem),
		},
		{
			name:      "a new version of the same object is not stale",
			previous:  items(deploymentBetaItem),
			desired:   items(deploymentItem),
			wantUnion: items(deploymentItem),
		},
		{
			name:      "same kind and name in another group is another object",
			previous:  items(otherDeploymentItem),
			desired:   items(deploymentItem),
			wantUnion: items(deploymentItem, otherDeploymentItem),
			wantStale: items(otherDeploymentItem),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := Union(test.previous, test.desired); !sameItems(got, test.wantUnion) {
				t.Errorf("union = %v, want %v", got, test.wantUnion)
			}
			if got := Stale(test.previous, test.desired); !sameItems(got, test.wantStale) {
				t.Errorf("stale = %v, want %v", got, test.wantStale)
			}
		})
	}
}

func sameItems(got, want []InventoryEntry) bool {
	if len(got) != len(want) {
		return false
	}
	for _, entry := range want {
		if !slices.Contains(got, entry) {
			return false
		}
	}
	return true
}

func TestInventoryOf(t *testing.T) {
	desired := DesiredEntries(classWith(configMap, deployment), "team-a")

	if got, want := InventoryOf(desired), items(configMapItem, deploymentItem); !sameItems(got, want) {
		t.Errorf("inventory = %v, want %v", got, want)
	}
	if got := InventoryOf([]*unstructured.Unstructured{}); len(got) != 0 {
		t.Errorf("inventory of nothing = %v, want empty", got)
	}
}

func TestInventoryAnnotationRoundTrip(t *testing.T) {
	namespace := &corev1.Namespace{}

	if err := SetInventory(namespace, items(deploymentItem, configMapItem)); err != nil {
		t.Fatalf("set inventory: %v", err)
	}
	got, err := ReadInventory(namespace)
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	if want := items(configMapItem, deploymentItem); !sameItems(got, want) {
		t.Errorf("inventory = %v, want %v", got, want)
	}
}

func TestInventoryAnnotationDoesNotDependOnOrder(t *testing.T) {
	first, second := &corev1.Namespace{}, &corev1.Namespace{}
	entries := items(otherDeploymentItem, serviceAccountItem, deploymentItem, configMapItem)
	reversed := slices.Clone(entries)
	slices.Reverse(reversed)

	if err := SetInventory(first, entries); err != nil {
		t.Fatalf("set inventory: %v", err)
	}
	if err := SetInventory(second, reversed); err != nil {
		t.Fatalf("set inventory: %v", err)
	}

	if a, b := first.Annotations[inventoryAnnotation], second.Annotations[inventoryAnnotation]; a == "" || a != b {
		t.Errorf("annotations differ or are empty: %q and %q", a, b)
	}
	if entries[0] != otherDeploymentItem {
		t.Errorf("the caller's slice was reordered: %v", entries)
	}
}

func TestInventoryAnnotationFormat(t *testing.T) {
	namespace := &corev1.Namespace{}

	if err := SetInventory(namespace, items(deploymentItem)); err != nil {
		t.Fatalf("set inventory: %v", err)
	}

	want := `[{"apiVersion":"apps/v1","kind":"Deployment","name":"a"}]`
	if got := namespace.Annotations[inventoryAnnotation]; got != want {
		t.Errorf("annotation = %s, want %s", got, want)
	}
}

func TestEmptyInventoryRemovesTheAnnotation(t *testing.T) {
	namespace := &corev1.Namespace{}
	namespace.Annotations = map[string]string{inventoryAnnotation: "[]", "keep": "me"}

	if err := SetInventory(namespace, nil); err != nil {
		t.Fatalf("set inventory: %v", err)
	}

	if _, found := namespace.Annotations[inventoryAnnotation]; found {
		t.Errorf("annotation is still there: %v", namespace.Annotations)
	}
	if namespace.Annotations["keep"] != "me" {
		t.Errorf("another annotation was changed: %v", namespace.Annotations)
	}
}

func TestReadInventory(t *testing.T) {
	namespace := &corev1.Namespace{}

	got, err := ReadInventory(namespace)
	if err != nil || len(got) != 0 {
		t.Errorf("without annotation: got %v and error %v, want empty and none", got, err)
	}

	namespace.Annotations = map[string]string{inventoryAnnotation: "not json"}
	if _, err := ReadInventory(namespace); err == nil {
		t.Error("broken annotation: got no error")
	}
}
