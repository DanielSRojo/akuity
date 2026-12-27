package controller

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/danielsrojo/akuity/api/v1alpha1"
)

const (
	denyEgress   = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"deny-egress"},"spec":{"podSelector":{},"policyTypes":["Egress"]}}`
	sharedOpen   = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"shared"},"spec":{"podSelector":{},"policyTypes":["Ingress"],"ingress":[{}]}}`
	sharedClosed = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"shared"},"spec":{"podSelector":{"matchLabels":{"tier":"closed"}},"policyTypes":["Ingress"]}}`
	rejected     = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"rejected"},"spec":{"podSelector":{},"policyTypes":["Sideways"]}}`
)

func TestSwitchingClassReplacesTheResources(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "switching", allowIngress, allowEgress)
	handMade := createDenyAllPolicy(t, k8sClient, "switching", "my-own-policy")
	mustReconcile(t, reconcile)

	switchClass(t, k8sClient, "switching", "internal", denyEgress)
	mustReconcile(t, reconcile)

	getPolicy(t, k8sClient, "switching", nameDenyEgress)
	expectNoPolicy(t, k8sClient, "switching", nameAllowIngress)
	expectNoPolicy(t, k8sClient, "switching", nameAllowEgress)
	expectUntouched(t, k8sClient, handMade)
	expectInventory(t, k8sClient, "switching", nameDenyEgress)
}

func TestEntrySharedByBothClassesIsUpdatedInPlace(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "sharing", sharedOpen)
	mustReconcile(t, reconcile)
	before := getPolicy(t, k8sClient, "sharing", "shared")

	switchClass(t, k8sClient, "sharing", "closed", sharedClosed)
	mustReconcile(t, reconcile)

	after := getPolicy(t, k8sClient, "sharing", "shared")
	if after.UID != before.UID {
		t.Error("the shared policy was deleted and created again")
	}
	if got := after.Spec.PodSelector.MatchLabels["tier"]; got != "closed" {
		t.Errorf("tier selector = %q, want the value of the new class", got)
	}
	if got := after.Labels[ownerClassLabel]; got != "closed" {
		t.Errorf("class label = %q, want %q", got, "closed")
	}
}

func TestDeleteSkipsMissingAndUnownedObjects(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "careful", allowIngress)
	handMade := createDenyAllPolicy(t, k8sClient, "careful", "listed-but-not-ours")
	setInventory(t, k8sClient, "careful",
		InventoryEntry{APIVersion: networkingAPIVersion, Kind: kindNetworkPolicy, Name: "listed-but-not-ours"},
		InventoryEntry{APIVersion: networkingAPIVersion, Kind: kindNetworkPolicy, Name: "never-created"},
		InventoryEntry{APIVersion: "gone.example.com/v1", Kind: "Widget", Name: "kind-was-removed"},
	)

	mustReconcile(t, reconcile)

	expectUntouched(t, k8sClient, handMade)
	expectInventory(t, k8sClient, "careful", nameAllowIngress)
}

func TestRejectedEntryIsNotRecorded(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "never-created", allowIngress, rejected)

	if err := reconcile(); err == nil {
		t.Fatal("reconcile: got no error, want the API server to reject the policy")
	}

	expectInventory(t, k8sClient, "never-created", nameAllowIngress)
}

func TestRecordedEntryStaysWhenItStopsBeingAccepted(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "recorded", sharedOpen)
	mustReconcile(t, reconcile)

	setEntries(t, k8sClient, "recorded", strings.Replace(sharedOpen, `["Ingress"]`, `["Sideways"]`, 1))
	if err := reconcile(); err == nil {
		t.Fatal("reconcile: got no error, want the API server to reject the policy")
	}

	getPolicy(t, k8sClient, "recorded", "shared")
	expectInventory(t, k8sClient, "recorded", "shared")
}

func TestRemovingTheLabelDeletesTheClassResources(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "unlabeling", allowIngress, allowEgress)
	handMade := createDenyAllPolicy(t, k8sClient, "unlabeling", "my-own-policy")
	mustReconcile(t, reconcile)

	removeClassLabel(t, k8sClient, "unlabeling")
	mustReconcile(t, reconcile)

	expectNoPolicy(t, k8sClient, "unlabeling", nameAllowIngress)
	expectNoPolicy(t, k8sClient, "unlabeling", nameAllowEgress)
	expectUntouched(t, k8sClient, handMade)
	if value, found := getNamespace(t, k8sClient, "unlabeling").Annotations[InventoryAnnotation]; found {
		t.Errorf("inventory annotation is still there: %s", value)
	}
}

func TestInterruptedSwitchIsFinishedByOneReconcile(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "interrupted", allowIngress)
	mustReconcile(t, reconcile)
	switchClass(t, k8sClient, "interrupted", "egress-only", denyEgress)

	alreadyApplied := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "interrupted",
			Name:      nameDenyEgress,
			Labels:    map[string]string{managedByLabel: fieldManager, ownerClassLabel: "egress-only"},
		},
		Spec: networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeEgress}},
	}
	create(t, k8sClient, alreadyApplied)
	setInventory(t, k8sClient, "interrupted",
		InventoryEntry{APIVersion: networkingAPIVersion, Kind: kindNetworkPolicy, Name: nameAllowIngress},
		InventoryEntry{APIVersion: networkingAPIVersion, Kind: kindNetworkPolicy, Name: nameDenyEgress},
	)

	mustReconcile(t, reconcile)

	expectPolicyNames(t, k8sClient, "interrupted", nameDenyEgress)
	expectInventory(t, k8sClient, "interrupted", nameDenyEgress)
}

func TestEntryThatBecomesInvalidKeepsItsResource(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "broken-edit", allowIngress, allowEgress)
	mustReconcile(t, reconcile)
	applied := getPolicy(t, k8sClient, "broken-edit", nameAllowIngress)

	setEntries(t, k8sClient, "broken-edit", allowIngress, allowEgress, allowIngress)
	mustReconcile(t, reconcile)

	expectUntouched(t, k8sClient, applied)
	expectInventory(t, k8sClient, "broken-edit", nameAllowEgress, nameAllowIngress)
}

func TestSwitchDeletesTheOldResourceOfAnInvalidEntry(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "leaving", sharedOpen)
	mustReconcile(t, reconcile)

	switchClass(t, k8sClient, "leaving", "broken", sharedClosed, sharedClosed, denyEgress)
	mustReconcile(t, reconcile)

	expectPolicyNames(t, k8sClient, "leaving", nameDenyEgress)
	expectInventory(t, k8sClient, "leaving", nameDenyEgress)
}

func setEntries(t *testing.T, k8sClient client.Client, className string, entries ...string) {
	t.Helper()
	var class v1alpha1.NamespaceClass
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Name: className}, &class); err != nil {
		t.Fatalf("get class %s: %v", className, err)
	}
	class.Spec = classWith(entries...).Spec
	if err := k8sClient.Update(t.Context(), &class); err != nil {
		t.Fatalf("update class %s: %v", className, err)
	}
}

func removeClassLabel(t *testing.T, k8sClient client.Client, namespaceName string) {
	t.Helper()
	namespace := getNamespace(t, k8sClient, namespaceName)
	patch := client.MergeFrom(namespace.DeepCopy())
	delete(namespace.Labels, classLabel)
	if err := k8sClient.Patch(t.Context(), namespace, patch); err != nil {
		t.Fatalf("remove class label: %v", err)
	}
}

func setInventory(t *testing.T, k8sClient client.Client, namespaceName string, entries ...InventoryEntry) {
	t.Helper()
	namespace := getNamespace(t, k8sClient, namespaceName)
	if err := SetInventory(namespace, entries); err != nil {
		t.Fatalf("set inventory: %v", err)
	}
	if err := k8sClient.Update(t.Context(), namespace); err != nil {
		t.Fatalf("update namespace: %v", err)
	}
}

func mustReconcile(t *testing.T, reconcile func() error) {
	t.Helper()
	if err := reconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
}

func switchClass(t *testing.T, k8sClient client.Client, namespaceName, className string, entries ...string) {
	t.Helper()
	class := classWith(entries...)
	class.Name = className
	create(t, k8sClient, class)

	namespace := getNamespace(t, k8sClient, namespaceName)
	patch := client.MergeFrom(namespace.DeepCopy())
	namespace.Labels[classLabel] = className
	if err := k8sClient.Patch(t.Context(), namespace, patch); err != nil {
		t.Fatalf("switch class: %v", err)
	}
}

func getNamespace(t *testing.T, k8sClient client.Client, name string) *corev1.Namespace {
	t.Helper()
	var namespace corev1.Namespace
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Name: name}, &namespace); err != nil {
		t.Fatalf("get namespace %s: %v", name, err)
	}
	return &namespace
}

func expectNoPolicy(t *testing.T, k8sClient client.Client, namespace, name string) {
	t.Helper()
	err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: name}, &networkingv1.NetworkPolicy{})
	if !apierrors.IsNotFound(err) {
		t.Errorf("get NetworkPolicy %s/%s: got error %v, want NotFound", namespace, name, err)
	}
}

func expectInventory(t *testing.T, k8sClient client.Client, namespace string, names ...string) {
	t.Helper()
	entries, err := ReadInventory(getNamespace(t, k8sClient, namespace))
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	got := make([]string, 0, len(entries))
	for _, entry := range entries {
		got = append(got, entry.Name)
	}
	slices.Sort(got)
	slices.Sort(names)
	if !slices.Equal(got, names) {
		t.Errorf("inventory names = %v, want %v", got, names)
	}
}
