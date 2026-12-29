# Installing uddi-operator

## Prerequisites

- OpenShift 4.16 or newer (Kubernetes 1.29 floor; the operator's CRDs and CSV declare
  `minKubeVersion: 1.29.0`). 4.16 is the design floor; the only version tried on a real
  cluster so far is 4.22.
- `cluster-admin` (or equivalent) access, to install a CatalogSource, an OperatorGroup, a
  Subscription and the operator's ClusterRoles/RoleBindings.
- The `oc` or `kubectl` CLI logged in to the target cluster.
- A Universal DDI tenant and API key, to create the `Connection` custom resource and its
  Secret once the operator is running (see [../README.md](../README.md) and
  [uddi-api-notes.md](uddi-api-notes.md)).

## Option A: install from the file-based catalog (recommended)

> **Note:** this path was exercised once, with `v1.0.0` on OpenShift 4.22 (ROSA with
> hosted control planes). If an image reference below does not resolve, build and push
> your own images (see [Option B](#option-b-developer-install-straight-from-source-no-olm))
> and substitute your own registry for `quay.io/ingmarorg`.

This installs the operator through OLM, from the file-based catalog image published by
[`release.yml`](../.github/workflows/release.yml) to
`quay.io/ingmarorg/uddi-operator-catalog`.

### 1. Add the CatalogSource

CatalogSources are cluster-scoped but conventionally created in `openshift-marketplace`,
where OpenShift's own default catalogs live:

```yaml
apiVersion: operators.coreos.com/v1alpha1
kind: CatalogSource
metadata:
  name: uddi-operator-catalog
  namespace: openshift-marketplace
spec:
  sourceType: grpc
  image: quay.io/ingmarorg/uddi-operator-catalog:v1.0.1   # pin to the release you want
  displayName: Universal DDI Operator Catalog
  publisher: uddi-operator authors
  updateStrategy:
    registryPoll:
      interval: 10m
```

Wait for it to report `READY`:

```console
$ oc get catalogsource uddi-operator-catalog -n openshift-marketplace -w
```

### 2. Pick a target namespace and (if needed) an OperatorGroup

The bundle's CSV supports all four install modes (`OwnNamespace`, `SingleNamespace`,
`MultiNamespace`, `AllNamespaces`), so pick whichever matches how many namespaces will hold
`Connection` and object-layer custom resources.

- **All namespaces** (simplest; watches every namespace): install into the existing
  `openshift-operators` namespace, which already has a global OperatorGroup, so step 2 can
  be skipped entirely.
- **One namespace, or a fixed list of namespaces**: create a namespace and an
  `OperatorGroup` scoped to it/them, for example:

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: uddi-operator-system
---
apiVersion: operators.coreos.com/v1
kind: OperatorGroup
metadata:
  name: uddi-operator-group
  namespace: uddi-operator-system
spec:
  targetNamespaces:
    - uddi-operator-system   # add more namespaces here for MultiNamespace
```

### 3. Create the Subscription

```yaml
apiVersion: operators.coreos.com/v1alpha1
kind: Subscription
metadata:
  name: uddi-operator
  namespace: uddi-operator-system   # or openshift-operators for the AllNamespaces route
spec:
  channel: alpha
  name: uddi-operator
  source: uddi-operator-catalog
  sourceNamespace: openshift-marketplace
  installPlanApproval: Automatic
  startingCSV: uddi-operator.v1.0.1
```

OLM creates the InstallPlan, deploys the `uddi-operator-controller-manager` Deployment and
installs the thirteen `uddi.infoblox.com` CRDs. Confirm with:

```console
$ oc get csv -n uddi-operator-system
$ oc get pods -n uddi-operator-system
$ oc get crds | grep uddi.infoblox.com
```

Then create a `Connection` custom resource and its Secret in each namespace that will own
object-layer resources (see the samples under [`../config/samples`](../config/samples)).

## Option B: developer install straight from source (no OLM)

Useful for iterating on the operator itself, or on a cluster without OLM/OperatorHub. Run
from the repository root, in a Linux or macOS shell (on Windows, use WSL; the Makefile
assumes a Unix toolchain):

```console
$ export KUBECONFIG=/path/to/your/kubeconfig
$ make install                                     # applies the CRDs only
$ make deploy IMG=quay.io/ingmarorg/uddi-operator:v1.0.1
```

`make deploy` renders `config/default` with `kustomize`, sets the manager image to `IMG`,
and applies it, creating the `uddi-operator-system` namespace, RBAC, and the
`controller-manager` Deployment. To build and push your own image first:

```console
$ make docker-build docker-push IMG=quay.io/<your-namespace>/uddi-operator:dev
$ make deploy IMG=quay.io/<your-namespace>/uddi-operator:dev
```

(Image builds need a container runtime.)

## Uninstall

**OLM install:**

```console
$ oc delete subscription uddi-operator -n uddi-operator-system
$ oc delete csv uddi-operator.v1.0.1 -n uddi-operator-system
$ oc delete catalogsource uddi-operator-catalog -n openshift-marketplace
```

CRDs are not removed automatically by OLM (to avoid deleting custom resources by
accident). Remove them explicitly once you have deleted or backed up any `Connection` and
object-layer custom resources that depend on them:

```console
$ oc get crds -o name | grep uddi.infoblox.com | xargs oc delete
```

**Developer install:**

```console
$ make undeploy
$ make uninstall
```

## Hardening

The default `config/default` deployment applies the following pod security settings:

**Pod and container hardening:**
- Pod-level: `runAsNonRoot: true`, seccomp profile set to `RuntimeDefault`
- Container-level: no privilege escalation, read-only root filesystem, all Linux
  capabilities dropped
- Explicit resource requests (CPU 10m, memory 64Mi) and limits (CPU 500m, memory 256Mi)
- A temporary `/tmp` volume (emptyDir) for the metrics server's self-signed certificate generation

These settings are designed to be compatible with the OpenShift `restricted-v2` security
context constraint, and the `v1.0.0` pod was admitted under it on OpenShift 4.22.

### High-availability overlay

For production deployments, use the `config/ha` overlay to run two replicas with a
PodDisruptionBudget and soft pod anti-affinity (the default stays one replica without a
PDB, since a PDB on a single leader-elected replica only blocks node drains):

```console
$ make kustomize                                   # installs bin/kustomize if missing
$ bin/kustomize build config/ha | oc apply -f -
```

This overlay sets:
- Two replicas of the manager Deployment
- A PodDisruptionBudget with `maxUnavailable: 1` (one replica can be disrupted at a time)
- Soft pod anti-affinity preferring to spread replicas across different nodes
  (`kubernetes.io/hostname`)

Leader election is already enabled, so only one replica reconciles at a time; the second
provides redundancy.

### Network policies

To restrict ingress and egress traffic to and from the manager pods, apply the
`config/network-policy` overlay. It is opt-in and not included in the default:

```console
$ make kustomize                                   # installs bin/kustomize if missing
$ bin/kustomize build config/network-policy | oc apply -f -
```

**Ingress:** Allows metrics scraping (TCP 8443) from OpenShift's monitoring namespaces:
- `openshift-monitoring` (system monitoring)
- `openshift-user-workload-monitoring` (user-workload monitoring for ServiceMonitors)

**Egress:** Allows the following traffic from the manager pods:
- DNS: UDP and TCP ports 53 and 5353 to the `openshift-dns` namespace
- Kubernetes API: TCP ports 443 and 6443 to any address (cluster API server and admission webhooks)
- HTTPS: TCP 443 to any address for `csp.infoblox.com` (Universal DDI API)

Note: NetworkPolicy cannot match host names; the HTTPS rule allows all TCP 443 egress.
If your cluster needs stricter egress controls, you may need to layer an Egress policy or
egress firewalls on top.

### Bundle and OLM

The pod security settings in `config/manager/manager.yaml` are picked up by `make bundle`
when the operator's ClusterServiceVersion (CSV) is regenerated. If you enable the HA
overlay or network policies in production, the CSV's install instructions should document
that the security settings are already applied and refer to this section.

## Releasing

Releases are published by [`release.yml`](../.github/workflows/release.yml), which runs when
a version tag is pushed. It runs all CI jobs on the tagged commit first and stops if one
fails. Then it pushes the manager, OLM bundle and catalog images to `quay.io/ingmarorg` for
amd64 and arm64, and creates the GitHub release with generated notes.

1. Set the new version in a pull request: `VERSION` in the `Makefile`, `ARG VERSION` in the
   `Dockerfile`, and `containerImage` and `olm.skipRange` in
   `config/manifests/bases/uddi-operator.clusterserviceversion.yaml`. Then run
   `make bundle`, which updates `config/manager/kustomization.yaml` and `bundle/`.
   `hack/check-version.sh` checks that they agree; CI runs it too.
2. After the merge, tag that commit and push the tag, for example
   `git tag v1.0.2 && git push origin v1.0.2`.
3. Edit the release notes on GitHub if you want more than the generated ones. A release (or
   draft) that already exists for the tag is left as it is.

`olm.skipRange` has to name the new version. The catalog holds one version only, so OLM
upgrades an older installation only when the range covers it.

A tag with a suffix, such as `v1.1.0-rc.1`, is published as a pre-release and does not move
the `latest` image tag.

### Credentials

The images need two repository secrets, under **Settings > Secrets and variables > Actions**:

- `QUAY_USERNAME`: the name of a quay.io robot account, e.g. `ingmarorg+uddi_operator_ci`,
  with write access to the `uddi-operator`, `uddi-operator-bundle` and
  `uddi-operator-catalog` repositories.
- `QUAY_PASSWORD`: that robot account's token. Treat it like a password.

The GitHub release uses the workflow's own `GITHUB_TOKEN`. CI never pushes an image, so it
runs without registry credentials.
