package controller

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/danielsrojo/akuity/api/v1alpha1"
)

const (
	classLabel   = "namespaceclass.akuity.io/name"
	fieldManager = "namespaceclass-controller"

	managedByLabel  = "namespaceclass.akuity.io/managed-by"
	ownerClassLabel = "namespaceclass.akuity.io/class"

	kindConfigMap     = "ConfigMap"
	kindDeployment    = "Deployment"
	kindNetworkPolicy = "NetworkPolicy"
	nameFromClass     = "from-class"
	nameAllowIngress  = "allow-ingress"
	nameDenyEgress    = "deny-egress"

	networkingAPIVersion = "networking.k8s.io/v1"

	allowIngress = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"allow-ingress"},"spec":{"podSelector":{},"policyTypes":["Ingress"],"ingress":[{}]}}`
	allowEgress  = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"allow-egress"},"spec":{"podSelector":{},"policyTypes":["Egress"],"egress":[{}]}}`
	clusterRole  = `{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"from-class"}}`
)

func TestNamespaceGetsTheResourcesOfItsClass(t *testing.T) {
	k8sClient := startController(t)

	class := classWith(allowIngress, allowEgress)
	class.Name = "public-network"
	create(t, k8sClient, class)

	t.Run("namespace created with the label", func(t *testing.T) {
		create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:   "web-portal",
			Labels: map[string]string{classLabel: class.Name},
		}})

		expectPolicies(t, k8sClient, "web-portal", nameAllowIngress, nameAllowEgress)
	})

	t.Run("label added to an existing namespace", func(t *testing.T) {
		namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "billing"}}
		create(t, k8sClient, namespace)

		patch := client.MergeFrom(namespace.DeepCopy())
		namespace.Labels = map[string]string{classLabel: class.Name}
		if err := k8sClient.Patch(t.Context(), namespace, patch); err != nil {
			t.Fatalf("label namespace: %v", err)
		}

		expectPolicies(t, k8sClient, "billing", nameAllowIngress, nameAllowEgress)
	})
}

func TestClusterScopedEntryIsNotCreated(t *testing.T) {
	k8sClient := startController(t)

	class := classWith(clusterRole, allowIngress)
	class.Name = "with-cluster-role"
	create(t, k8sClient, class)
	create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   "payments",
		Labels: map[string]string{classLabel: class.Name},
	}})

	expectPolicies(t, k8sClient, "payments", nameAllowIngress)

	var role rbacv1.ClusterRole
	err := k8sClient.Get(t.Context(), client.ObjectKey{Name: nameFromClass}, &role)
	if !apierrors.IsNotFound(err) {
		t.Errorf("get ClusterRole: got error %v, want NotFound", err)
	}
}

func TestChildrenCarryTheOwnershipLabels(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "owned", allowIngress)

	if err := reconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	policy := getPolicy(t, k8sClient, "owned", nameAllowIngress)
	for label, want := range map[string]string{
		managedByLabel:  fieldManager,
		ownerClassLabel: "owned",
	} {
		if got := policy.Labels[label]; got != want {
			t.Errorf("label %s: got %q, want %q", label, got, want)
		}
	}

	if err := reconcile(); err != nil {
		t.Errorf("reconcile of an owned resource: %v", err)
	}
}

func TestUnownedResourceWithTheSameNameIsNotOverwritten(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "collision", allowIngress)
	handMade := createDenyAllPolicy(t, k8sClient, "collision", nameAllowIngress)

	if err := reconcile(); err == nil {
		t.Error("reconcile: got no error, want a conflict")
	}

	expectUntouched(t, k8sClient, handMade)
}

func TestHandMadeResourceIsLeftAlone(t *testing.T) {
	k8sClient, reconcile := startReconciler(t, "hand-made", allowIngress)
	handMade := createDenyAllPolicy(t, k8sClient, "hand-made", "my-own-policy")

	if err := reconcile(); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	getPolicy(t, k8sClient, "hand-made", nameAllowIngress)
	expectUntouched(t, k8sClient, handMade)
}

func startReconciler(t *testing.T, name string, entries ...string) (client.Client, func() error) {
	t.Helper()
	_, k8sClient := startCluster(t)

	class := classWith(entries...)
	class.Name = name
	create(t, k8sClient, class)
	create(t, k8sClient, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   name,
		Labels: map[string]string{classLabel: name},
	}})

	reconciler := &NamespaceReconciler{Client: k8sClient}
	return k8sClient, func() error {
		_, err := reconciler.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKey{Name: name}})
		return err
	}
}

func createDenyAllPolicy(t *testing.T, k8sClient client.Client, namespace, name string) *networkingv1.NetworkPolicy {
	t.Helper()
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec:       networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}},
	}
	create(t, k8sClient, policy)
	return policy
}

func getPolicy(t *testing.T, k8sClient client.Client, namespace, name string) *networkingv1.NetworkPolicy {
	t.Helper()
	var policy networkingv1.NetworkPolicy
	if err := k8sClient.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: name}, &policy); err != nil {
		t.Fatalf("get NetworkPolicy %s/%s: %v", namespace, name, err)
	}
	return &policy
}

func expectUntouched(t *testing.T, k8sClient client.Client, before *networkingv1.NetworkPolicy) {
	t.Helper()
	after := getPolicy(t, k8sClient, before.Namespace, before.Name)
	if after.ResourceVersion != before.ResourceVersion {
		t.Errorf("NetworkPolicy %s/%s was modified: %+v", before.Namespace, before.Name, after)
	}
}

func startCluster(t *testing.T) (*rest.Config, client.Client) {
	t.Helper()

	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("start envtest: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stop envtest: %v", err)
		}
	})

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clientgoscheme.AddToScheme, v1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatalf("build scheme: %v", err)
		}
	}

	k8sClient, err := client.NewWithWatch(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("create client: %v", err)
	}
	return cfg, k8sClient
}

func startController(t *testing.T, options ...func(*NamespaceReconciler)) client.Client {
	t.Helper()
	cfg, k8sClient := startCluster(t)

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		Scheme:     k8sClient.Scheme(),
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Controller: config.Controller{SkipNameValidation: new(true)},
	})
	if err != nil {
		t.Fatalf("create manager: %v", err)
	}
	namespaces := &NamespaceReconciler{Client: mgr.GetClient(), Recorder: mgr.GetEventRecorder(fieldManager)}
	for _, option := range options {
		option(namespaces)
	}
	if err := namespaces.SetupWithManager(mgr); err != nil {
		t.Fatalf("set up reconciler: %v", err)
	}
	if err := (&NamespaceClassReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		t.Fatalf("set up class reconciler: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- mgr.Start(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Errorf("run manager: %v", err)
		}
	})

	return k8sClient
}

func create(t *testing.T, k8sClient client.Client, obj client.Object) {
	t.Helper()
	if err := k8sClient.Create(t.Context(), obj); err != nil {
		t.Fatalf("create %T %s: %v", obj, obj.GetName(), err)
	}
}

func expectPolicies(t *testing.T, k8sClient client.Client, namespace string, names ...string) {
	t.Helper()

	for _, name := range names {
		var policy networkingv1.NetworkPolicy
		key := client.ObjectKey{Namespace: namespace, Name: name}

		deadline := time.Now().Add(10 * time.Second)
		for {
			err := k8sClient.Get(t.Context(), key, &policy)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("NetworkPolicy %s was not created: %v", key, err)
			}
			time.Sleep(100 * time.Millisecond)
		}

		applied := slices.ContainsFunc(policy.ManagedFields, func(entry metav1.ManagedFieldsEntry) bool {
			return entry.Manager == fieldManager && entry.Operation == metav1.ManagedFieldsOperationApply
		})
		if !applied {
			t.Errorf("NetworkPolicy %s was not server-side applied by %q: %+v", key, fieldManager, policy.ManagedFields)
		}
	}
}
