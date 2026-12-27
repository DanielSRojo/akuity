package controller

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/events"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestInventoryIsWrittenBeforeTheResourcesAreApplied(t *testing.T) {
	k8sClient, _ := startReconciler(t, "write-ahead", allowIngress)
	failing := intercepted(t, k8sClient, interceptor.Funcs{
		Apply: func(ctx context.Context, c client.WithWatch, obj runtime.ApplyConfiguration, opts ...client.ApplyOption) error {
			options := &client.ApplyOptions{}
			options.ApplyOptions(opts)
			if len(options.DryRun) > 0 {
				return c.Apply(ctx, obj, opts...)
			}
			return errors.New("connection lost")
		},
	})

	if _, err := reconcileNamespace(t, &NamespaceReconciler{Client: failing}, "write-ahead"); err == nil {
		t.Fatal("reconcile: got no error, want the apply to fail")
	}

	expectInventory(t, k8sClient, "write-ahead", nameAllowIngress)
}

func TestForbiddenPruneKeepsTheEntryWithoutFailingTheNamespace(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "revoked", allowIngress)
	mustReconcile(t, reconcile)
	recorder := events.NewFakeRecorder(10)
	reconciler := &NamespaceReconciler{
		Client: intercepted(t, k8sClient, interceptor.Funcs{
			Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if _, child := obj.(*unstructured.Unstructured); child && key.Name == nameAllowIngress {
					return apierrors.NewForbidden(networkingv1.Resource("networkpolicies"), key.Name, errors.New("grant revoked"))
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}),
		Recorder:     recorder,
		ResyncPeriod: time.Hour,
	}

	switchClass(t, k8sClient, "revoked", "egress-only", denyEgress)
	if _, err := reconcileNamespace(t, reconciler, "revoked"); err != nil {
		t.Fatalf("reconcile after switch: %v", err)
	}

	getPolicy(t, k8sClient, "revoked", "deny-egress")
	getPolicy(t, k8sClient, "revoked", nameAllowIngress)
	expectInventory(t, k8sClient, "revoked", "deny-egress", nameAllowIngress)
	if got, found := getNamespace(t, k8sClient, "revoked").Annotations[FailuresAnnotation]; found {
		t.Errorf("failures annotation = %q, want none", got)
	}
	select {
	case event := <-recorder.Events:
		if !strings.Contains(event, "PruneForbidden") || !strings.Contains(event, nameAllowIngress) {
			t.Errorf("event = %q, want a PruneForbidden warning naming the entry", event)
		}
	default:
		t.Error("no event was recorded")
	}

	removeClassLabel(t, k8sClient, "revoked")
	result, err := reconcileNamespace(t, reconciler, "revoked")
	if err != nil {
		t.Fatalf("reconcile after label removal: %v", err)
	}
	expectInventory(t, k8sClient, "revoked", nameAllowIngress)
	if result.RequeueAfter != time.Hour {
		t.Errorf("RequeueAfter = %s, want a retry while an entry is left to prune", result.RequeueAfter)
	}
}

func intercepted(t *testing.T, k8sClient client.Client, funcs interceptor.Funcs) client.Client {
	t.Helper()
	watching, ok := k8sClient.(client.WithWatch)
	if !ok {
		t.Fatalf("client %T cannot be intercepted", k8sClient)
	}
	return interceptor.NewClient(watching, funcs)
}

func reconcileNamespace(t *testing.T, reconciler *NamespaceReconciler, name string) (ctrl.Result, error) {
	t.Helper()
	return reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Name: name}})
}
