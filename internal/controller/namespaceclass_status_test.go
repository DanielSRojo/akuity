package controller

import (
	"strings"
	"testing"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/danielsrojo/akuity/api/v1alpha1"
)

const (
	readyCondition = "Ready"

	unknownKind            = `{"apiVersion":"example.com/v1","kind":"Widget","metadata":{"name":"no-such-kind"}}`
	egressInFixedNamespace = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"allow-egress","namespace":"elsewhere"},"spec":{"podSelector":{}}}`
)

func TestClassStatusCountsTheNamespacesUsingIt(t *testing.T) {
	k8sClient := startController(t)
	createNamespacesOfClass(t, k8sClient, "counted", "count-a", "count-b", "count-c")

	expectNamespaceCount(t, k8sClient, "counted", 3)

	removeClassLabel(t, k8sClient, "count-a")

	expectNamespaceCount(t, k8sClient, "counted", 2)
}

func TestClassStatusFollowsTheGeneration(t *testing.T) {
	k8sClient := startController(t)
	createClass(t, k8sClient, "generations", allowIngress)

	expectReady(t, k8sClient, "generations", metav1.ConditionTrue)

	setEntries(t, k8sClient, "generations", allowIngress, allowEgress)

	eventually(t, "the status observes generation 2", func() bool {
		class := getClass(t, k8sClient, "generations")
		return class.Generation == 2 && class.Status.ObservedGeneration == 2
	})
}

func TestClassStatusNamesTheFailingEntries(t *testing.T) {
	k8sClient := startController(t)

	for name, tc := range map[string]struct {
		entries []string
		failing string
	}{
		"fixed-namespace": {[]string{allowIngress, egressInFixedNamespace}, nameAllowEgress},
		"duplicate":       {[]string{allowIngress, allowIngress}, nameAllowIngress},
		"cluster-scoped":  {[]string{clusterRole, allowIngress}, nameFromClass},
		"unknown-kind":    {[]string{unknownKind, allowIngress}, "no-such-kind"},
	} {
		t.Run(name, func(t *testing.T) {
			createClass(t, k8sClient, name, tc.entries...)

			condition := expectReady(t, k8sClient, name, metav1.ConditionFalse)

			if !strings.Contains(condition.Message, tc.failing) {
				t.Errorf("message does not name %q: %q", tc.failing, condition.Message)
			}
		})
	}
}

func TestClassStatusWriteEnqueuesNoNamespaces(t *testing.T) {
	k8sClient := startController(t)
	createNamespacesOfClass(t, k8sClient, "quiet", "quiet-a")
	expectNamespaceCount(t, k8sClient, "quiet", 1)
	time.Sleep(time.Second)

	policy := getPolicy(t, k8sClient, "quiet-a", nameAllowIngress)
	if err := k8sClient.Delete(t.Context(), policy); err != nil {
		t.Fatalf("delete policy: %v", err)
	}
	class := getClass(t, k8sClient, "quiet")
	patch := client.MergeFrom(class.DeepCopy())
	class.Status.NamespaceCount = 99
	if err := k8sClient.Status().Patch(t.Context(), class, patch); err != nil {
		t.Fatalf("patch class status: %v", err)
	}
	time.Sleep(2 * time.Second)

	key := client.ObjectKey{Namespace: "quiet-a", Name: nameAllowIngress}
	if err := k8sClient.Get(t.Context(), key, &networkingv1.NetworkPolicy{}); !apierrors.IsNotFound(err) {
		t.Errorf("the namespace was reconciled after a status write: got error %v, want NotFound", err)
	}
}

func createClass(t *testing.T, k8sClient client.Client, name string, entries ...string) {
	t.Helper()
	class := classWith(entries...)
	class.Name = name
	create(t, k8sClient, class)
}

func getClass(t *testing.T, k8sClient client.Client, name string) *v1alpha1.NamespaceClass {
	t.Helper()
	var class v1alpha1.NamespaceClass
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Name: name}, &class); err != nil {
		t.Fatalf("get class %s: %v", name, err)
	}
	return &class
}

func expectNamespaceCount(t *testing.T, k8sClient client.Client, className string, want int32) {
	t.Helper()
	eventually(t, className+" reports its namespace count", func() bool {
		return getClass(t, k8sClient, className).Status.NamespaceCount == want
	})
}

func expectReady(t *testing.T, k8sClient client.Client, className string, want metav1.ConditionStatus) metav1.Condition {
	t.Helper()
	var condition metav1.Condition
	eventually(t, className+" has Ready="+string(want), func() bool {
		found := meta.FindStatusCondition(getClass(t, k8sClient, className).Status.Conditions, readyCondition)
		if found == nil || found.Status != want {
			return false
		}
		condition = *found
		return true
	})
	return condition
}
