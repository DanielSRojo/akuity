# Design

## Context

Cluster admins want to define named classes of namespaces, such as `public-network` and `internal-network`, and have each namespace of a class receive the same set of extra resources automatically.

![Controller overview](assets/overview.png)

## API shape

### Which group and version, and is it cluster-scoped?

The API is `namespaceclass.akuity.io/v1alpha1`, and `NamespaceClass` is cluster-scoped. The group matches the prefix of the namespace label in the spec, and `v1alpha1` says that the shape may still change.

I rejected namespaced classes. Namespaces are cluster-scoped and share classes, so a namespaced class would have to live in an unrelated namespace.

### How does a class describe any kind of resource, and what is lost?

`spec.resources` is a list of complete manifests, stored as `runtime.RawExtension` with unknown fields preserved. The API server requires `apiVersion`, `kind` and a non-empty `metadata.name` on each entry, and accepts at most 35 entries.

The controller checks the other rules itself:

- An entry must not set `metadata.namespace`.
- Two entries must not share a group, kind and name. The version is ignored, because two versions of a group refer to the same object.
- The kind must be served by the cluster and must be namespaced. A cluster-scoped object would be shared between namespaces and would outlive them.

The first two rules are not in the CRD schema for different reasons. A CEL rule on an embedded resource can't read `metadata.namespace`, and a CEL duplicate check over these strings exceeds the cost budget for more than about 5 entries.

What is lost is validation of the contents. A typo inside a `NetworkPolicy` is found when the controller applies it, and not when the class is created.

Rejected alternatives:

- Typed fields for each kind, because they can't hold any kind of resource.
- Templates, because they add a rendering step that the spec doesn't ask for.
- A reference to a ConfigMap or a Git repository, because it adds a second object to keep in sync.
- A typed header with `apiVersion`, `kind` and `metadata.name`, because it needs custom JSON marshalling.

### What goes in status?

The class status has `observedGeneration`, `namespaceCount` and a `Ready` condition. `Ready` is `False` when an entry is invalid or when applying or deleting it failed in any namespace, and the message names the entry and the reason.

The namespace controller records its failures in the `namespaceclass.akuity.io/failures` annotation on the namespace. The class controller reads the annotations and is the only writer of the class status. The annotation holds a reason code without the error text, so it doesn't change between retries.

`namespaceCount` counts every namespace with the label, including excluded ones.

I rejected a condition on the namespace status, because the controller would compete with other writers of that status.

## Ownership and cleanup

### How does the controller know what it created, and what breaks with manual edits?

Each created resource gets the labels `namespaceclass.akuity.io/managed-by` and `namespaceclass.akuity.io/class`. The namespace gets the annotation `namespaceclass.akuity.io/inventory`, which lists the `apiVersion`, `kind` and name of each applied resource.

Labels alone are not enough, because the old class may have used any kind, and finding its resources would mean listing every kind in the cluster.

The inventory is written before anything is created, so it always lists at least what the controller has created. A restart at any point therefore leaves enough information for the next reconcile to finish. A new entry is recorded only if a server dry run accepts it.

![Switching classes](assets/switching-classes.png)

| Manual edit | Result |
| --- | --- |
| A field that the class sets is changed | It is restored on the next reconcile |
| A managed resource is deleted | It is created again on the next reconcile |
| The `managed-by` label is removed | The controller reports a conflict and leaves the object alone |
| The inventory annotation is edited | Resources can be left behind and never deleted |
| The `managed-by` label is added to another object | The controller treats the object as its own |

Rejected alternatives:

- `ownerReferences` to the class, because deleting a class would delete its resources everywhere.
- `ownerReferences` to the namespace, because deleting a namespace already deletes its contents.
- The inventory in the class status, because a class doesn't know which class a namespace used before.
- A finalizer on the namespace, because there is nothing to clean up and a finalizer could block deletion.
- Writing the inventory after applying, because a restart in between would leave resources that no inventory lists.

### Namespace deleted, label removed, class missing or deleted?

![Reconcile flow](assets/reconcile-flow.png)

- Namespace deleted: the controller does nothing, because Kubernetes deletes the contents.
- Label removed: the controller deletes the resources in the inventory that still have the `managed-by` label.
- Class missing: the controller records a `ClassNotFound` event and changes nothing. Creating the class triggers a new reconcile.
- Class deleted: the resources stay, so an accidental deletion doesn't remove network policies. They are no longer restored if edited or deleted.

## Reconciliation

### What triggers a reconcile, how does a class change find its namespaces, and how does it scale?

The namespace controller reconciles one namespace at a time, and is triggered by:

- A change to a namespace that has the class label or the inventory annotation. The annotation keeps the trigger working after the label is removed.
- A class being created or deleted, or its spec changing. A field index on the class label finds the namespaces of the class.
- A periodic requeue, every 10 minutes by default.

The class controller is triggered by changes to classes and to labeled namespaces.

Managed resources are not watched, because their kinds are not known when the controller is built. A watch added at runtime for each kind would restore resources sooner, but I rejected it because of the extra informer and RBAC handling.

One edit to a class with N namespaces queues N reconciles. Each controller runs one reconcile at a time, which is the controller-runtime default. It has not been load tested.

### Apply strategy, field manager, and who wins on conflict?

![Sync steps](assets/sync.png)

Resources are applied with server-side apply under the field manager `namespaceclass-controller`, and ownership is forced. The class wins for every field it sets, and other fields are left alone. A list that Kubernetes treats as a single field, such as the `ingress` list of a `NetworkPolicy`, is replaced as a whole.

Forcing applies only to fields. An existing object without the `managed-by` label is never overwritten.

The annotations on the namespace are written with a merge patch and an optimistic lock. The inventory is a single string, so a patch computed from a stale copy could drop entries. With the lock, the API server rejects such a patch and the reconcile is retried.

Rejected alternatives:

- `Get` followed by `Update`, because it causes more conflicts and overwrites fields that the class doesn't set.
- A merge patch for the resources, because without field ownership there is no safe way to remove a field that left the class.

### Is every reconcile safe to run twice?

Yes. A second apply of the same content doesn't change the object, and the annotations and the class status are only patched when they differ. The tests `TestSecondReconcileWritesNothing`, `TestRetryingARejectedEntryWritesNothing` and `TestInterruptedSwitchIsFinishedByOneReconcile` cover it.

### What happens when one resource out of five fails?

The other four are still applied. The errors are collected, and the reconcile is retried with a backoff that grows to about 17 minutes.

- A new entry that the dry run rejects is not recorded.
- An entry that was already applied stays in the inventory, and the object keeps its old content.
- A resource that can't be deleted stays in the inventory and is retried.
- A delete that RBAC forbids records a `PruneForbidden` event and is not treated as an error. The periodic requeue retries it.
- An invalid entry that the same class applied before is left in place, so one editing mistake can't remove a resource from every namespace of the class. A resource from a previous class is still deleted.

Old resources are deleted even when a new one fails. A namespace that switches class can therefore have neither until the class is fixed.

An unserved kind or version is not treated like an invalid entry. If a class edit changes an applied entry to a version that the cluster doesn't serve, for example through a typo, the resource is deleted and the reconcile reports no error. The class status shows `Ready=False`. A temporary test confirmed the behaviour, and it is not fixed.

## Security

### What RBAC does the controller need, and is it an escalation path?

The controller can get, list, watch, patch and update namespaces, create and patch events, read classes and update their status. It also has the usual leader election permissions.

For the resources in a class, it uses an aggregated `ClusterRole`. The project grants `NetworkPolicy`, `ServiceAccount` and `ResourceQuota`. An admin adds a kind by creating a `ClusterRole` with the label `namespaceclass.akuity.io/aggregate-to-controller: "true"`. I rejected a wildcard grant, because anyone who can create a class could then create anything.

It is still an escalation path. Someone who can edit a class can have the controller create any granted kind in every namespace of the class, without having rights on that kind. By default only cluster admins can edit classes, and they must be trusted as much as the controller. Someone who can edit the labels of a namespace can also choose its class, or remove it.

I rejected a validating webhook that checks the editor's own permissions for each entry. It would close the gap, but it needs a server and TLS certificates, and it adds a way for class changes to fail.

With another month I would:

1. Add the validating webhook.
2. Keep resources whose entry became unserved, in the same way as invalid entries.
3. Load test a class edit with many namespaces.

### Should it ever touch system namespaces?

No. The controller skips `kube-system`, `kube-public`, `kube-node-lease` and `akuity-system`, its own namespace. The `--excluded-namespaces` flag replaces the whole list, so a deployment in another namespace has to set it. RBAC grants are cluster-wide, so only the check in the code protects these namespaces.

## Dependencies

- `sigs.k8s.io/controller-runtime` provides the manager, cache, work queue, client and test environment.
- `k8s.io/apimachinery` provides object metadata, unstructured objects and API errors.
- `k8s.io/api` provides the built-in types, such as `Namespace`.
- `k8s.io/client-go` provides the scheme, authentication plugins and event recorder.
