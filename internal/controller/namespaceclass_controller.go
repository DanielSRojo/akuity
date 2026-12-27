package controller

import (
	"context"
	"fmt"
	"strings"

	"github.com/danielsrojo/akuity/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const conditionReady = "Ready"

type NamespaceClassReconciler struct {
	client.Client
}

func (r *NamespaceClassReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var class v1alpha1.NamespaceClass
	if err := r.Get(ctx, req.NamespacedName, &class); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	var namespaces corev1.NamespaceList
	if err := r.List(ctx, &namespaces, client.MatchingFields{classIndex: class.Name}); err != nil {
		return ctrl.Result{}, fmt.Errorf("list namespaces of class: %w", err)
	}
	failures, err := r.failingEntries(&class)
	if err != nil {
		return ctrl.Result{}, err
	}
	failures = append(failures, applyFailures(namespaces.Items)...)

	before := class.DeepCopy()
	class.Status.ObservedGeneration = class.Generation
	class.Status.NamespaceCount = int32(len(namespaces.Items))
	meta.SetStatusCondition(&class.Status.Conditions, readyFor(class.Generation, failures))
	if equality.Semantic.DeepEqual(before.Status, class.Status) {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{}, r.Status().Patch(ctx, &class, client.MergeFrom(before))
}

func (r *NamespaceClassReconciler) failingEntries(class *v1alpha1.NamespaceClass) ([]string, error) {
	valid, invalid := CheckEntries(class)

	var failures []string
	for _, entry := range invalid {
		failures = append(failures, fmt.Sprintf("%s %s: %s", entry.Kind, entry.Name, entry.Reason))
	}
	for _, obj := range valid {
		namespaced, err := r.IsObjectNamespaced(obj)
		switch {
		case meta.IsNoMatchError(err):
			failures = append(failures, fmt.Sprintf("%s %s: kind is not served by the cluster", obj.GetKind(), obj.GetName()))
		case err != nil:
			return nil, fmt.Errorf("scope of %s %s: %w", obj.GetKind(), obj.GetName(), err)
		case !namespaced:
			failures = append(failures, fmt.Sprintf("%s %s: kind is cluster-scoped", obj.GetKind(), obj.GetName()))
		}
	}
	return failures, nil
}

func readyFor(generation int64, failures []string) metav1.Condition {
	condition := metav1.Condition{
		Type:               conditionReady,
		Status:             metav1.ConditionTrue,
		Reason:             "EntriesValid",
		ObservedGeneration: generation,
	}
	if len(failures) > 0 {
		condition.Status = metav1.ConditionFalse
		condition.Reason = "InvalidEntries"
		condition.Message = strings.Join(failures, "; ")
	}
	return condition
}

func (r *NamespaceClassReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.NamespaceClass{}).
		Watches(&corev1.Namespace{}, handler.EnqueueRequestsFromMapFunc(classOfRequest)).
		Named("namespaceclass").
		Complete(r)
}

func classOfRequest(_ context.Context, namespace client.Object) []reconcile.Request {
	names := classOfNamespace(namespace)
	requests := make([]reconcile.Request, 0, len(names))
	for _, name := range names {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKey{Name: name}})
	}
	return requests
}
