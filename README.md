# NamespaceClass

`NamespaceClass` is a cluster-scoped custom resource that lists the resources a namespace of that class should have. A controller creates them in every namespace labeled `namespaceclass.akuity.io/name=<class>`, and keeps them in line when the namespace switches class, the label is removed or the class changes.

![What the controller does](docs/assets/spec.png)

## Design summary

- A class holds complete manifests in `spec.resources`, so any namespaced kind works. The cost is that the API server does not validate the contents of each entry.
- Resources are applied with server-side apply under one field manager. The fields a class sets are restored if edited, and other fields are left alone.
- The namespace annotation `namespaceclass.akuity.io/inventory` records what was applied. It is written before anything is created, so a restart cannot lose track of a resource.
- The controller only deletes or overwrites objects that carry its `managed-by` label.
- Deleting a class leaves its resources in place, so an accidental deletion does not remove resources.
- A class reports a `Ready` condition and the number of namespaces that use it.
- The controller can only manage kinds it has been granted. The project grants `NetworkPolicy`, `ServiceAccount` and `ResourceQuota`. To add a kind, create a `ClusterRole` labeled `namespaceclass.akuity.io/aggregate-to-controller: "true"`.
- `kube-system`, `kube-public`, `kube-node-lease` and the controller's own namespace are skipped.

## Run on kind

Docker, `kind`, `kubectl`, `make` and Go (the version in `go.mod`) are required. Run these from the project root.

```sh
kind create cluster --name namespaceclass
kubectl config use-context kind-namespaceclass

docker build -t controller:dev .
kind load docker-image controller:dev --name namespaceclass
make deploy IMG=controller:dev
kubectl -n akuity-system rollout status deployment/akuity-controller-manager

kubectl apply -k config/samples
kubectl create namespace web-portal
kubectl label namespace web-portal namespaceclass.akuity.io/name=public-network
kubectl -n web-portal get networkpolicy
```

`make deploy` writes the image name into `config/manager/kustomization.yaml`, so restore that file before you commit.

The last command shows `allow-public-ingress`. It can take a few seconds to appear while the controller becomes leader.

`hack/demo.sh` walks through create, switch, class update, delete and one planned failure, and pauses before each step. Run it on a cluster where no namespace has a class label yet, so delete `web-portal` first. It builds and deploys the controller itself.

## Tests

```sh
make test
```

This runs the unit tests and the envtest tests. It needs no cluster. The first run downloads the tools and the envtest binaries.

```sh
hack/e2e.sh
```

This is the end-to-end script. It checks create, switch and class update on a real cluster. It needs the `namespaceclass` kind cluster from [Run on kind](#run-on-kind) and stops if the current context is not `kind-namespaceclass`. It builds and deploys the controller itself, and removes its test namespaces and classes when it ends. The controller stays deployed.

[The design doc](docs/01-design.md) describes the decisions behind the controller and the alternatives that were rejected.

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

- Anyone who can edit a class can make the controller create any kind it has been granted, in any namespace that uses the class, even without rights on that kind themselves. Trust class editors as much as the controller.
- The contents of each entry are checked only when the controller applies it, so a typo in a `NetworkPolicy` shows up in the class status and not when the class is created.
- The kind of a resource is not watched. A resource that is deleted or edited by hand is restored on the next resync, 10 minutes by default (`--resync-period`), or sooner if the namespace or its class changes.
- Deleting a class leaves its resources in place, and they are no longer restored if edited or deleted.
- Editing the inventory annotation by hand can leave resources behind that the controller never deletes. Removing the `managed-by` label from a resource makes the controller report a conflict and stop updating it.
- The controller treats any object labeled namespaceclass.akuity.io/managed-by: namespaceclass-controller as its own. If you add that label to an object you created, and a class has an entry with the same kind and name, the controller overwrites the fields the class sets.
- The inventory records the API version of each resource. If a CRD stops serving that version, for example after a move from v1alpha1 to v1, the controller gets "no match" when it tries to prune the resource. It treats the resource as deleted and removes it from the inventory, but the object still exists and is never pruned. You have to delete it by hand.
- If you switch a namespace to a class that doesn't exist, Reconcile returns early and the old failures annotation stays. It clears after the next clean sync.
- A namespace with a failing entry is retried with a backoff that grows up to 1000 seconds, about 17 minutes. That replaces the resync period while the failure lasts, so a deleted or edited resource in the same namespace can take that long to be restored.
