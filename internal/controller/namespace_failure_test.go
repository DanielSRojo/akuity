package controller

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	nameAllowEgress = "allow-egress"

	rejectedPolicy = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"broken"},"spec":{"podSelector":{},"policyTypes":["Sideways"]}}`
	allowDNS       = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"allow-dns"},"spec":{"podSelector":{},"policyTypes":["Egress"],"egress":[{"ports":[{"protocol":"UDP","port":53}]}]}}`
	denyAll        = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"deny-all"},"spec":{"podSelector":{},"policyTypes":["Ingress"]}}`
)

func TestRejectedEntryDoesNotBlockTheOthers(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "partial", allowIngress, allowEgress, rejectedPolicy, allowDNS, denyAll)
	applied := []string{nameAllowIngress, nameAllowEgress, "allow-dns", "deny-all"}

	err := reconcile()
	if err == nil || !strings.Contains(err.Error(), "broken") {
		t.Errorf("reconcile: got error %v, want one naming the rejected entry", err)
	}

	expectPolicyNames(t, k8sClient, "partial", applied...)

	entries, err := ReadInventory(getNamespace(t, k8sClient, "partial"))
	if err != nil {
		t.Fatalf("read inventory: %v", err)
	}
	for _, name := range applied {
		if !slices.ContainsFunc(entries, func(entry InventoryEntry) bool { return entry.Name == name }) {
			t.Errorf("inventory %v does not list %s", entries, name)
		}
	}
}

func TestClassStatusShowsARejectedEntryUntilItIsFixed(t *testing.T) {
	k8sClient := startController(t)
	createClass(t, k8sClient, "rejected", allowIngress, rejectedPolicy)
	create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   "rejected-a",
		Labels: map[string]string{classLabel: "rejected"},
	}})

	condition := expectReady(t, k8sClient, "rejected", metav1.ConditionFalse)
	if !strings.Contains(condition.Message, "broken") {
		t.Errorf("message does not name the rejected entry: %q", condition.Message)
	}

	setEntries(t, k8sClient, "rejected", allowIngress)

	expectReady(t, k8sClient, "rejected", metav1.ConditionTrue)
}

func TestClassStatusShowsAFailureInOneOfItsNamespaces(t *testing.T) {
	k8sClient := startController(t)
	for _, name := range []string{"healthy", "conflicted"} {
		create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{classLabel: "shared"},
		}})
	}
	createDenyAllPolicy(t, k8sClient, "conflicted", nameAllowIngress)

	createClass(t, k8sClient, "shared", allowIngress)

	expectPolicies(t, k8sClient, "healthy", nameAllowIngress)
	condition := expectReady(t, k8sClient, "shared", metav1.ConditionFalse)
	if !strings.Contains(condition.Message, nameAllowIngress) {
		t.Errorf("message does not name the conflicting entry: %q", condition.Message)
	}
}

func TestUnservedKindDoesNotBlockTheOthers(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "unserved", unknownKind, allowIngress)

	if err := reconcile(); err != nil {
		t.Logf("reconcile: %v", err)
	}

	expectPolicyNames(t, k8sClient, "unserved", nameAllowIngress)
}
