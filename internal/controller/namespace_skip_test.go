package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	fixedNamespacePolicy = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"fixed","namespace":"default"},"spec":{"podSelector":{}}}`
	namedServiceAccount  = `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"from-class"}}`
)

func TestNamespaceIsSkipped(t *testing.T) {
	_, k8sClient := startCluster(t)

	class := classWith(allowIngress)
	class.Name = "public-network"
	create(t, k8sClient, class)

	reconciler := &NamespaceReconciler{
		Client:             k8sClient,
		ExcludedNamespaces: sets.New("kube-system"),
		Recorder:           events.NewFakeRecorder(10),
	}
	reconcile := func(t *testing.T, name string) {
		t.Helper()
		request := ctrl.Request{NamespacedName: client.ObjectKey{Name: name}}
		if _, err := reconciler.Reconcile(t.Context(), request); err != nil {
			t.Fatalf("reconcile %s: %v", name, err)
		}
	}
	labeled := func(name, className string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{classLabel: className},
		}}
	}

	t.Run("class does not exist", func(t *testing.T) {
		create(t, k8sClient, labeled("orphan", "no-such-class"))

		reconcile(t, "orphan")

		expectNoPolicies(t, k8sClient, "orphan")
	})

	t.Run("namespace without the label", func(t *testing.T) {
		create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "unlabeled"}})

		reconcile(t, "unlabeled")

		expectNoPolicies(t, k8sClient, "unlabeled")
	})

	t.Run("terminating namespace", func(t *testing.T) {
		namespace := labeled("going-away", class.Name)
		create(t, k8sClient, namespace)
		if err := k8sClient.Delete(t.Context(), namespace); err != nil {
			t.Fatalf("delete namespace: %v", err)
		}

		reconcile(t, "going-away")

		expectNoPolicies(t, k8sClient, "going-away")
	})

	t.Run("excluded namespace", func(t *testing.T) {
		var namespace corev1.Namespace
		if err := k8sClient.Get(t.Context(), client.ObjectKey{Name: "kube-system"}, &namespace); err != nil {
			t.Fatalf("get kube-system: %v", err)
		}
		patch := client.MergeFrom(namespace.DeepCopy())
		namespace.Labels[classLabel] = class.Name
		if err := k8sClient.Patch(t.Context(), &namespace, patch); err != nil {
			t.Fatalf("label kube-system: %v", err)
		}

		reconcile(t, "kube-system")

		expectNoPolicies(t, k8sClient, "kube-system")
	})
}

func TestEntryWithFixedNamespaceIsSkipped(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "fixed-namespace", fixedNamespacePolicy, allowIngress, allowEgress)

	if err := reconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	expectPolicyNames(t, k8sClient, "fixed-namespace", nameAllowEgress, nameAllowIngress)
	expectNoPolicies(t, k8sClient, "default")
}

func TestDuplicateEntriesAreSkipped(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "duplicates", allowIngress, allowIngress, namedServiceAccount)

	if err := reconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	expectNoPolicies(t, k8sClient, "duplicates")

	var account corev1.ServiceAccount
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: "duplicates", Name: nameFromClass}, &account); err != nil {
		t.Errorf("get ServiceAccount: %v", err)
	}
}

func expectNoPolicies(t *testing.T, k8sClient client.Client, namespace string) {
	t.Helper()
	expectPolicyNames(t, k8sClient, namespace)
}

func expectPolicyNames(t *testing.T, k8sClient client.Client, namespace string, want ...string) {
	t.Helper()
	var policies networkingv1.NetworkPolicyList
	if err := k8sClient.List(t.Context(), &policies, client.InNamespace(namespace)); err != nil {
		t.Fatalf("list NetworkPolicies in %s: %v", namespace, err)
	}
	got := sets.New[string]()
	for _, policy := range policies.Items {
		got.Insert(policy.Name)
	}
	if !got.Equal(sets.New(want...)) {
		t.Errorf("NetworkPolicies in %s: got %v, want %v", namespace, sets.List(got), want)
	}
}
