package controller

import (
	"context"
	"errors"
	"fmt"

	"github.com/danielsrojo/akuity/api/v1alpha1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

const (
	ClassLabel      = "namespaceclass.akuity.io/name"
	ManagedByLabel  = "namespaceclass.akuity.io/managed-by"
	OwnerClassLabel = "namespaceclass.akuity.io/class"
	FieldManager    = "namespaceclass-controller"
)

var errConflict = errors.New("resource exists and is not managed by this controller")

type NamespaceReconciler struct {
	client.Client
	ExcludedNamespaces sets.Set[string]
}

// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch;update;patch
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
				log.Info("class does not exist", "class", className)
				return ctrl.Result{}, nil
			}
			return ctrl.Result{}, err
		}
	}

	return ctrl.Result{}, r.sync(ctx, &namespace, &class)
}

func (r *NamespaceReconciler) sync(ctx context.Context, namespace *corev1.Namespace, class *v1alpha1.NamespaceClass) error {
	desired, err := r.namespacedEntries(ctx, class, namespace.Name)
	if err != nil {
		return err
	}
	previous, err := ReadInventory(namespace)
	if err != nil {
		return err
	}
	current := InventoryOf(desired)

	if err := r.writeInventory(ctx, namespace, Union(previous, current)); err != nil {
		return err
	}
	for _, obj := range desired {
		if err := r.applyEntry(ctx, obj, class.Name); err != nil {
			return fmt.Errorf("apply %s %s: %w", obj.GetKind(), obj.GetName(), err)
		}
	}
	skipped := skippedKeys(class)
	var kept []InventoryEntry
	for _, entry := range Stale(previous, current) {
		keep, err := r.pruneEntry(ctx, namespace.Name, entry, class.Name, skipped.Has(entry.key()))
		if err != nil {
			return fmt.Errorf("delete %s %s: %w", entry.Kind, entry.Name, err)
		}
		if keep {
			kept = append(kept, entry)
		}
	}

	return r.writeInventory(ctx, namespace, append(current, kept...))
}

func (r *NamespaceReconciler) namespacedEntries(ctx context.Context, class *v1alpha1.NamespaceClass, namespace string) ([]*unstructured.Unstructured, error) {
	var entries []*unstructured.Unstructured
	for _, obj := range DesiredEntries(class, namespace) {
		namespaced, err := r.IsObjectNamespaced(obj)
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

func (r *NamespaceReconciler) writeInventory(ctx context.Context, namespace *corev1.Namespace, entries []InventoryEntry) error {
	before := namespace.DeepCopy()
	if err := SetInventory(namespace, entries); err != nil {
		return err
	}
	if namespace.Annotations[InventoryAnnotation] == before.Annotations[InventoryAnnotation] {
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

func (r *NamespaceReconciler) applyEntry(ctx context.Context, obj *unstructured.Unstructured, className string) error {
	if err := r.checkOwnership(ctx, obj); err != nil {
		return err
	}
	setOwnershipLabels(obj, className)
	return r.Apply(ctx, client.ApplyConfigurationFromUnstructured(obj),
		client.FieldOwner(FieldManager), client.ForceOwnership)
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
	return ctrl.NewControllerManagedBy(mgr).
		For(&corev1.Namespace{}).
		Named("namespace").
		Complete(r)
}
