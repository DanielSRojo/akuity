# NamespaceClass

## Run on kind

You need Docker, `kind`, `kubectl`, `make` and Go (the version in `go.mod`). Run these from the project root.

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
