package controller

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	eventsv1 "k8s.io/api/events/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/danielsrojo/akuity/api/v1alpha1"
)

const allowIngressFromFrontend = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"allow-ingress"},"spec":{"podSelector":{"matchLabels":{"tier":"frontend"}},"policyTypes":["Ingress"],"ingress":[{}]}}`

func TestCreatingAClassReachesEveryNamespaceThatNamesIt(t *testing.T) {
	k8sClient := startController(t)

	waiting := []string{"team-a", "team-b", "team-c"}
	for _, name := range waiting {
		create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{classLabel: "late"},
		}})
	}
	create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "bystander"}})

	class := classWith(allowIngress)
	class.Name = "late"
	create(t, k8sClient, class)

	for _, name := range waiting {
		expectPolicies(t, k8sClient, name, nameAllowIngress)
	}
	expectNoPolicy(t, k8sClient, "bystander", nameAllowIngress)
}

func TestClassEditsReachEveryNamespaceOfTheClass(t *testing.T) {
	k8sClient := startController(t)
	namespaces := createNamespacesOfClass(t, k8sClient, "edited", "edit-a", "edit-b", "edit-c")

	t.Run("entry added", func(t *testing.T) {
		setEntries(t, k8sClient, "edited", allowIngress, allowEgress)

		for _, namespace := range namespaces {
			expectPolicies(t, k8sClient, namespace, nameAllowIngress, nameAllowEgress)
		}
	})

	t.Run("entry changed", func(t *testing.T) {
		setEntries(t, k8sClient, "edited", allowIngressFromFrontend, allowEgress)

		for _, namespace := range namespaces {
			eventually(t, namespace+"/allow-ingress selects the frontend tier", func() bool {
				policy := getPolicy(t, k8sClient, namespace, nameAllowIngress)
				return policy.Spec.PodSelector.MatchLabels["tier"] == "frontend"
			})
		}
	})

	t.Run("entry removed", func(t *testing.T) {
		setEntries(t, k8sClient, "edited", allowIngressFromFrontend)

		for _, namespace := range namespaces {
			eventually(t, namespace+"/allow-egress is deleted", func() bool {
				key := client.ObjectKey{Namespace: namespace, Name: nameAllowEgress}
				return apierrors.IsNotFound(k8sClient.Get(t.Context(), key, &networkingv1.NetworkPolicy{}))
			})
			getPolicy(t, k8sClient, namespace, nameAllowIngress)
		}
	})
}

func TestDeletingAClassLeavesItsResources(t *testing.T) {
	k8sClient := startController(t)
	namespaces := createNamespacesOfClass(t, k8sClient, "doomed", "orphan-a", "orphan-b")

	before := make([]*networkingv1.NetworkPolicy, 0, len(namespaces))
	for _, namespace := range namespaces {
		before = append(before, getPolicy(t, k8sClient, namespace, nameAllowIngress))
	}

	if err := k8sClient.Delete(t.Context(), &v1alpha1.NamespaceClass{ObjectMeta: metav1.ObjectMeta{Name: "doomed"}}); err != nil {
		t.Fatalf("delete class: %v", err)
	}
	for _, namespace := range namespaces {
		eventually(t, namespace+" has a warning event naming the missing class", func() bool {
			return hasWarning(t, k8sClient, namespace, "doomed")
		})
	}

	for _, policy := range before {
		expectUntouched(t, k8sClient, policy)
		expectInventory(t, k8sClient, policy.Namespace, nameAllowIngress)
	}
}

func hasWarning(t *testing.T, k8sClient client.Client, namespace, mentioning string) bool {
	t.Helper()
	var events eventsv1.EventList
	if err := k8sClient.List(t.Context(), &events); err != nil {
		t.Fatalf("list events: %v", err)
	}
	return slices.ContainsFunc(events.Items, func(event eventsv1.Event) bool {
		return event.Regarding.Kind == "Namespace" && event.Regarding.Name == namespace &&
			event.Type == corev1.EventTypeWarning && strings.Contains(event.Note, mentioning)
	})
}

func createNamespacesOfClass(t *testing.T, k8sClient client.Client, className string, names ...string) []string {
	t.Helper()
	class := classWith(allowIngress)
	class.Name = className
	create(t, k8sClient, class)

	for _, name := range names {
		create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{classLabel: className},
		}})
	}
	for _, name := range names {
		expectPolicies(t, k8sClient, name, nameAllowIngress)
	}
	return names
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting until %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
