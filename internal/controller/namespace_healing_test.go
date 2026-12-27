package controller

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestManuallyDeletedResourceIsRecreated(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "deleted", allowIngress)
	mustReconcile(t, reconcile)
	policy := getPolicy(t, k8sClient, "deleted", nameAllowIngress)
	if err := k8sClient.Delete(t.Context(), policy); err != nil {
		t.Fatalf("delete policy: %v", err)
	}

	mustReconcile(t, reconcile)

	getPolicy(t, k8sClient, "deleted", nameAllowIngress)
}

func TestManualEditOfAClassFieldIsReverted(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "edited", allowIngress, objectLimits)
	mustReconcile(t, reconcile)

	policy := getPolicy(t, k8sClient, "edited", nameAllowIngress)
	policy.Spec.PodSelector.MatchLabels = map[string]string{"tier": "narrowed"}
	policy.Spec.Ingress = []networkingv1.NetworkPolicyIngressRule{}
	policy.Annotations = map[string]string{"owner": "platform"}
	if err := k8sClient.Update(t.Context(), policy); err != nil {
		t.Fatalf("edit policy: %v", err)
	}
	var quota corev1.ResourceQuota
	quotaKey := client.ObjectKey{Namespace: "edited", Name: "object-limits"}
	if err := k8sClient.Get(t.Context(), quotaKey, &quota); err != nil {
		t.Fatalf("get quota: %v", err)
	}
	quota.Spec.Hard[corev1.ResourcePods] = resource.MustParse("500")
	if err := k8sClient.Update(t.Context(), &quota); err != nil {
		t.Fatalf("edit quota: %v", err)
	}

	mustReconcile(t, reconcile)

	policy = getPolicy(t, k8sClient, "edited", nameAllowIngress)
	if len(policy.Spec.PodSelector.MatchLabels) != 0 {
		t.Errorf("pod selector = %v, want the empty selector of the class", policy.Spec.PodSelector.MatchLabels)
	}
	if len(policy.Spec.Ingress) != 1 {
		t.Errorf("ingress rules = %v, want the one rule of the class", policy.Spec.Ingress)
	}
	if got := policy.Annotations["owner"]; got != "platform" {
		t.Errorf("annotation the class does not set = %q, want it kept", got)
	}
	if err := k8sClient.Get(t.Context(), quotaKey, &quota); err != nil {
		t.Fatalf("get quota: %v", err)
	}
	if got := quota.Spec.Hard[corev1.ResourcePods]; got.String() != "20" {
		t.Errorf("pods limit = %s, want 20", got.String())
	}
}

func TestDeletedResourceIsRecreatedWithoutAnyOtherChange(t *testing.T) {
	k8sClient := startController(t, func(r *NamespaceReconciler) { r.ResyncPeriod = time.Second })
	createClass(t, k8sClient, "periodic", allowIngress)
	create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   "periodic",
		Labels: map[string]string{classLabel: "periodic"},
	}})
	expectReady(t, k8sClient, "periodic", metav1.ConditionTrue)
	expectPolicies(t, k8sClient, "periodic", nameAllowIngress)
	time.Sleep(2 * time.Second)

	if err := k8sClient.Delete(t.Context(), getPolicy(t, k8sClient, "periodic", nameAllowIngress)); err != nil {
		t.Fatalf("delete policy: %v", err)
	}

	expectPolicies(t, k8sClient, "periodic", nameAllowIngress)
}

func TestOnlyManagedNamespacesAreRequeued(t *testing.T) {
	k8sClient, _ := startReconciler(t, "requeued", allowIngress)
	reconciler := &NamespaceReconciler{Client: k8sClient, ResyncPeriod: time.Hour}
	expectRequeueAfter := func(t *testing.T, want time.Duration) {
		t.Helper()
		result, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Name: "requeued"}})
		if err != nil {
			t.Fatalf("reconcile: %v", err)
		}
		if result.RequeueAfter != want {
			t.Errorf("RequeueAfter = %s, want %s", result.RequeueAfter, want)
		}
	}

	expectRequeueAfter(t, time.Hour)

	reconciler.ExcludedNamespaces = sets.New("requeued")
	expectRequeueAfter(t, 0)
	reconciler.ExcludedNamespaces = nil

	removeClassLabel(t, k8sClient, "requeued")
	expectRequeueAfter(t, 0)
}
