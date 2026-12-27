package controller

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func namespaceWith(labels, annotations map[string]string) *corev1.Namespace {
	return &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "web-portal", Labels: labels, Annotations: annotations},
	}
}

func TestManagedNamespacePredicate(t *testing.T) {
	classed := map[string]string{ClassLabel: "any-class"}
	inventoried := map[string]string{InventoryAnnotation: `[{"apiVersion":"v1","kind":"ConfigMap","name":"a"}]`}
	unrelated := map[string]string{"team": "web"}

	plain := namespaceWith(unrelated, unrelated)
	labeled := namespaceWith(classed, nil)
	managed := namespaceWith(classed, inventoried)
	unlabeled := namespaceWith(nil, inventoried)

	created := []struct {
		name      string
		namespace *corev1.Namespace
		want      bool
	}{
		{name: "neither label nor inventory", namespace: plain, want: false},
		{name: "class label", namespace: labeled, want: true},
		{name: "inventory without label", namespace: unlabeled, want: true},
		{name: "label and inventory", namespace: managed, want: true},
	}
	for _, test := range created {
		t.Run("create with "+test.name, func(t *testing.T) {
			got := managedNamespacePredicate().Create(event.CreateEvent{Object: test.namespace})
			if got != test.want {
				t.Errorf("got %t, want %t", got, test.want)
			}
		})
	}

	updated := []struct {
		name   string
		before *corev1.Namespace
		after  *corev1.Namespace
		want   bool
	}{
		{name: "unmanaged namespace changes", before: plain, after: plain, want: false},
		{name: "label is added", before: plain, after: labeled, want: true},
		{name: "label is removed and inventory remains", before: managed, after: unlabeled, want: true},
		{name: "managed namespace changes", before: managed, after: managed, want: true},
		{name: "label is removed with nothing applied", before: labeled, after: plain, want: false},
	}
	for _, test := range updated {
		t.Run("update when "+test.name, func(t *testing.T) {
			got := managedNamespacePredicate().Update(event.UpdateEvent{ObjectOld: test.before, ObjectNew: test.after})
			if got != test.want {
				t.Errorf("got %t, want %t", got, test.want)
			}
		})
	}
}
