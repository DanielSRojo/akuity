# NamespaceClass

## How this project was scaffolded

This project was created with kubebuilder 4.16.0, which is pinned in `mise.toml`. It uses controller-runtime v0.25.0. These two commands were run from the project root:

```sh
kubebuilder init --domain akuity.io --repo github.com/danielsrojo/akuity
kubebuilder create api --group namespaceclass --version v1alpha1 --kind NamespaceClass --resource --controller=false --namespaced=false
```

What each flag does:

- `--domain akuity.io` is the suffix of the API group. With `--group namespaceclass` the full group is `namespaceclass.akuity.io`.
- `--repo` is the Go module path written to `go.mod`.
- `--resource` creates the Go types for the `NamespaceClass` API.
- `--controller=false` skips the reconciler that kubebuilder would create for `NamespaceClass`. The controller in this project reconciles Namespaces, so it is written separately.
- `--namespaced=false` makes `NamespaceClass` cluster-scoped.

Kubebuilder records these choices in the `PROJECT` file.

## Known Limitations

The controller treats any object labeled namespaceclass.akuity.io/managed-by: namespaceclass-controller as its own. If you add that label to an object you created, and a class has an entry with the same kind and name, the controller overwrites the fields the class sets.

The inventory records the API version of each resource. If a CRD stops serving that version, for example after a move from v1alpha1 to v1, the controller gets "no match" when it tries to prune the resource. It treats the resource as deleted and removes it from the inventory, but the object still exists and is never pruned. You have to delete it by hand.

If you switch a namespace to a class that doesn't exist, Reconcile returns early and the old failures annotation stays. It clears after the next clean sync.

A namespace with a failing entry is retried with a backoff that grows up to 1000 seconds, about 17 minutes. That replaces the resync period while the failure lasts, so a deleted or edited resource in the same namespace can take that long to be restored.
