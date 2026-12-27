package controller

import (
	"maps"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	workloadAccount = `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"workload"},"automountServiceAccountToken":false}`
	objectLimits    = `{"apiVersion":"v1","kind":"ResourceQuota","metadata":{"name":"object-limits"},"spec":{"hard":{"pods":"20","requests.cpu":"1000m"}}}`
)

func TestSecondReconcileWritesNothing(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "idempotent", allowDNS, workloadAccount, objectLimits)
	mustReconcile(t, reconcile)

	expectNoWrites(t, k8sClient, "idempotent", func() { mustReconcile(t, reconcile) })
}

func TestRetryingARejectedEntryWritesNothing(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "retrying", allowIngress, rejectedPolicy)
	failReconcile := func() {
		if err := reconcile(); err == nil {
			t.Fatal("reconcile: got no error, want the API server to reject the policy")
		}
	}
	failReconcile()

	expectNoWrites(t, k8sClient, "retrying", failReconcile)
}

func expectNoWrites(t *testing.T, k8sClient client.Client, namespace string, act func()) {
	t.Helper()
	before := resourceVersions(t, k8sClient, namespace)

	// managedFields timestamps have one second resolution, so a write within the same second can go unnoticed.
	time.Sleep(1100 * time.Millisecond)
	act()

	if after := resourceVersions(t, k8sClient, namespace); !maps.Equal(before, after) {
		t.Errorf("resource versions changed:\nbefore %v\nafter  %v", before, after)
	}
}

func resourceVersions(t *testing.T, k8sClient client.Client, namespace string) map[string]string {
	t.Helper()
	current := getNamespace(t, k8sClient, namespace)
	versions := map[string]string{"Namespace/" + namespace: current.ResourceVersion}

	entries, err := ReadInventory(current)
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	for _, entry := range entries {
		obj := &unstructured.Unstructured{}
		obj.SetAPIVersion(entry.APIVersion)
		obj.SetKind(entry.Kind)
		err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: entry.Name}, obj)
		if client.IgnoreNotFound(err) != nil {
			t.Fatalf("get %s %s: %v", entry.Kind, entry.Name, err)
		}
		versions[entry.Kind+"/"+entry.Name] = obj.GetResourceVersion()
	}
	return versions
}
