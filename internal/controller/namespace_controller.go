package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielsrojo/akuity/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	ClassLabel      = "namespaceclass.akuity.io/name"
	ManagedByLabel  = "namespaceclass.akuity.io/managed-by"
	OwnerClassLabel = "namespaceclass.akuity.io/class"
	FieldManager    = "namespaceclass-controller"
	classIndex      = "classLabel"
	maxEventNote    = 1024
)

var errConflict = errors.New("resource exists and is not managed by this controller")

type NamespaceReconciler struct {
	client.Client
	ExcludedNamespaces sets.Set[string]
	Recorder           events.EventRecorder
	ResyncPeriod       time.Duration
}

// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch
// +kubebuilder:rbac:groups=namespaceclass.akuity.io,resources=namespaceclasses,verbs=get;list;watch
// +kubebuilder:rbac:groups=namespaceclass.akuity.io,resources=namespaceclasses/status,verbs=get;update;patch

func (r *NamespaceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var namespace corev1.Namespace
	if err := r.Get(ctx, req.NamespacedName, &namespace); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	className := namespace.Labels[ClassLabel]
	log := logf.FromContext(ctx)

	if r.ExcludedNamespaces.Has(namespace.Name) {
		if className != "" {
			log.Info("namespace is excluded", "class", className)
		}
		return ctrl.Result{}, nil
	}
	if !namespace.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}

	var class v1alpha1.NamespaceClass
	if className != "" {
		if err := r.Get(ctx, types.NamespacedName{Name: className}, &class); err != nil {
			if apierrors.IsNotFound(err) {
				r.Recorder.Eventf(&namespace, nil, corev1.EventTypeWarning, "ClassNotFound", "Reconcile", "class %q does not exist", className)
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, err
		}
	}

	pruneBlocked, err := r.sync(ctx, &namespace, &class)
	if err != nil {
		return ctrl.Result{}, err
	}
	if className == "" && !pruneBlocked {
		return ctrl.Result{}, nil
	}
	return ctrl.Result{RequeueAfter: r.ResyncPeriod}, nil
}

func (r *NamespaceReconciler) sync(ctx context.Context, namespace *corev1.Namespace, class *v1alpha1.NamespaceClass) (pruneBlocked bool, err error) {
	desired, err := r.namespacedEntries(ctx, class, namespace.Name)
	if err != nil {
		return false, err
	}
	previous, err := ReadInventory(namespace)
	if err != nil {
		return false, err
	}
	var (
		failed   []error
		failures []Failure
	)
	fail := func(action, kind, name string, err error) {
		failed = append(failed, fmt.Errorf("%s %s %s: %w", action, kind, name, err))
		failures = append(failures, Failure{kind, name, failureReason(err)})
	}

	recorded := sets.New[entryKey]()
	for _, entry := range previous {
		recorded.Insert(entry.key())
	}
	var admitted []*unstructured.Unstructured
	for i, entry := range InventoryOf(desired) {
		if !recorded.Has(entry.key()) {
			if err := r.applyEntry(ctx, desired[i].DeepCopy(), class.Name, client.DryRunAll); err != nil {
				fail("apply", entry.Kind, entry.Name, err)
				continue
			}
		}
		admitted = append(admitted, desired[i])
	}
	current := InventoryOf(admitted)

	if err := r.patchNamespace(ctx, namespace, func() error {
		return SetInventory(namespace, Union(previous, current))
	}); err != nil {
		return false, err
	}
	for _, obj := range admitted {
		if err := r.applyEntry(ctx, obj, class.Name); err != nil {
			fail("apply", obj.GetKind(), obj.GetName(), err)
		}
	}

	skipped := skippedKeys(class)
	var (
		kept    []InventoryEntry
		blocked []string
	)
	for _, entry := range Stale(previous, current) {
		keep, err := r.pruneEntry(ctx, namespace.Name, entry, class.Name, skipped.Has(entry.key()))
		switch {
		case apierrors.IsForbidden(err):
			logf.FromContext(ctx).Info("prune forbidden", "kind", entry.Kind, "name", entry.Name, "error", err.Error())
			blocked = append(blocked, entry.Kind+" "+entry.Name)
			keep = true
		case err != nil:
			fail("delete", entry.Kind, entry.Name, err)
			keep = true
		}
		if keep {
			kept = append(kept, entry)
		}
	}
	if len(blocked) > 0 {
		pruneBlocked = true
		r.Recorder.Eventf(namespace, nil, corev1.EventTypeWarning, "PruneForbidden", "Prune",
			"%s", pruneForbiddenNote(blocked))
	}

	return pruneBlocked, errors.Join(append(failed, r.patchNamespace(ctx, namespace, func() error {
		if err := SetFailures(namespace, failures); err != nil {
			return err
		}
		return SetInventory(namespace, append(current, kept...))
	}))...)
}

func (r *NamespaceReconciler) namespacedEntries(ctx context.Context, class *v1alpha1.NamespaceClass, namespace string) ([]*unstructured.Unstructured, error) {
	var entries []*unstructured.Unstructured
	for _, obj := range DesiredEntries(class, namespace) {
		namespaced, err := r.IsObjectNamespaced(obj)
		if meta.IsNoMatchError(err) {
			logf.FromContext(ctx).Info("skipping unserved kind", "kind", obj.GetKind(), "name", obj.GetName())
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("scope of %s %s: %w", obj.GetKind(), obj.GetName(), err)
		}
		if !namespaced {
			logf.FromContext(ctx).Info("skipping cluster-scoped entry", "kind", obj.GetKind(), "name", obj.GetName())
			continue
		}
		entries = append(entries, obj)
	}
	return entries, nil
}

func (r *NamespaceReconciler) patchNamespace(ctx context.Context, namespace *corev1.Namespace, change func() error) error {
	before := namespace.DeepCopy()
	if err := change(); err != nil {
		return err
	}
	if equality.Semantic.DeepEqual(before.Annotations, namespace.Annotations) {
		return nil
	}
	return r.Patch(ctx, namespace, client.MergeFromWithOptions(before, client.MergeFromWithOptimisticLock{}))
}

func (r *NamespaceReconciler) pruneEntry(ctx context.Context, namespace string, entry InventoryEntry, className string, skipped bool) (kept bool, err error) {
	existing := &unstructured.Unstructured{}
	existing.SetAPIVersion(entry.APIVersion)
	existing.SetKind(entry.Kind)

	err = r.Get(ctx, types.NamespacedName{Namespace: namespace, Name: entry.Name}, existing)
	if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if existing.GetLabels()[ManagedByLabel] != FieldManager {
		return false, nil
	}
	if skipped && existing.GetLabels()[OwnerClassLabel] == className {
		return true, nil
	}

	return false, client.IgnoreNotFound(r.Delete(ctx, existing, client.PropagationPolicy(metav1.DeletePropagationBackground)))
}

func (r *NamespaceReconciler) applyEntry(ctx context.Context, obj *unstructured.Unstructured, className string, opts ...client.ApplyOption) error {
	if err := r.checkOwnership(ctx, obj); err != nil {
		return err
	}
	setOwnershipLabels(obj, className)
	return r.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj),
		append(opts, client.FieldOwner(FieldManager), client.ForceOwnership)...)
}

func (r *NamespaceReconciler) checkOwnership(ctx context.Context, obj *unstructured.Unstructured) error {
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(obj.GroupVersionKind())
	err := r.Get(ctx, client.ObjectKeyFromObject(obj), existing)
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if existing.GetLabels()[ManagedByLabel] != FieldManager {
		return errConflict
	}
	return nil
}

func setOwnershipLabels(obj *unstructured.Unstructured, className string) {
	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[ManagedByLabel] = FieldManager
	labels[OwnerClassLabel] = className
	obj.SetLabels(labels)
}

func (r *NamespaceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &corev1.Namespace{}, classIndex, classOfNamespace); err != nil {
		return fmt.Errorf("index namespaces by class: %w", err)
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Namespace{}, builder.WithPredicates(managedNamespacePredicate())).
		Watches(&v1alpha1.NamespaceClass{}, handler.EnqueueRequestsFromMapFunc(r.namespacesOfClass),
			builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("namespace").
		Complete(r)
}

func classOfNamespace(obj client.Object) []string {
	if name := obj.GetLabels()[ClassLabel]; name != "" {
		return []string{name}
	}
	return nil
}

func (r *NamespaceReconciler) namespacesOfClass(ctx context.Context, class client.Object) []reconcile.Request {
	var namespaces corev1.NamespaceList
	if err := r.List(ctx, &namespaces, client.MatchingFields{classIndex: class.GetName()}); err != nil {
		logf.FromContext(ctx).Error(err, "list namespaces of class", "class", class.GetName())
		return nil
	}
	requests := make([]reconcile.Request, 0, len(namespaces.Items))
	for _, namespace := range namespaces.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&namespace)})
	}
	return requests
}

func managedNamespacePredicate() predicate.Predicate {
	return predicate.NewPredicateFuncs(func(obj client.Object) bool {
		_, labeled := obj.GetLabels()[ClassLabel]
		_, applied := obj.GetAnnotations()[InventoryAnnotation]
		return labeled || applied
	})
}

func pruneForbiddenNote(blocked []string) string {
	const prefix = "not allowed to prune "
	note := prefix + strings.Join(blocked, ", ")
	for shown := len(blocked) - 1; len(note) > maxEventNote; shown-- {
		note = fmt.Sprintf("%s%s and %d more", prefix, strings.Join(blocked[:shown], ", "), len(blocked)-shown)
	}
	return note
}
