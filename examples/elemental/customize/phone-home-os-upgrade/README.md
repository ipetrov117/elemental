# Steps

## Prepare IBS related credentials

### Configure IBS certificate on the Rancher mgmt cluster

> **NOTE:** Only necessary for the examples, as the LCM images are in IBS.

Transfer the IBS certificate on your [mgmt cluster](../single-node-mgmt-cluster/README.md) and create a secret for it:

```bash
# Assumes the transferred IBS certificate is named ca.crt
kubectl create secret generic internal-suse-ca \
  -n fleet-default \
  --from-file=cacerts=./ca.crt
```

### Configure IBS certificate on the phone-home cluster

> **NOTE:** Only necessary for the examples, as the LCM images are in IBS.

Transfer the IBS certificate on your [phone-home node](../phone-home/README.md) and execute the following steps:

```bash
mkdir -p /etc/rancher/rke2/certs

# Assumes the transferred IBS certificate is named ca.crt
install -m 0644 ca.crt /etc/rancher/rke2/certs/internal-suse-ca.crt

tee /etc/rancher/rke2/registries.yaml >/dev/null <<'EOF'
configs:
  "registry.suse.de":
    tls:
      ca_file: /etc/rancher/rke2/certs/internal-suse-ca.crt
EOF

systemctl restart rke2-server
```

### Configure IBS certificate for the LCM chart

Transfer the IBS certificate on your [phone-home node](../phone-home/README.md) and execute the following steps:

```bash
kubectl create namespace elemental-system
kubectl create secret generic internal-suse-ca \
  -n elemental-system \
  --from-file=ca.crt=./ca.crt
```

## Deploying LCM and dependencies

On the running `single-node-mgmt-cluster` run the following:

```bash
kubectl apply -f - <<'EOF'
apiVersion: fleet.cattle.io/v1alpha1
kind: GitRepo
metadata:
  name: elemental-lifecycle-manager
  namespace: fleet-default
spec:
  repo: https://github.com/ipetrov117/elemental.git
  branch: hackweek

  helmSecretName: internal-suse-ca
  helmRepoURLRegex: '^oci://registry\.suse\.de(/|$)'

  paths:
    - examples/elemental/customize/phone-home-os-upgrade/fleet/cert-manager
    - examples/elemental/customize/phone-home-os-upgrade/fleet/elemental-lifecycle-manager-crds
    - examples/elemental/customize/phone-home-os-upgrade/fleet/elemental-lifecycle-manager

  targets:
    - clusterName: <REPLACE_ME> # Replace with the actual cluster name as seen in Rancher
EOF
```

Look at the `GitRepo` resource in Rancher under `Continuous Delivery -> Resources -> GitRepos`.

> **NOTE:** There are use-cases where the `GitRepo` will wrongfully fail with 'no such host' or 'network unreachable' errors caused
> due to flaky networking, in such use-cases make sure to retry the resource with the following command:
> ```bash
> kubectl -n fleet-default patch gitrepo elemental-lifecycle-manager --type merge \
>   -p "{\"spec\":{\"forceSyncGeneration\":$(date +%s)}}"
> ```

## Starting the OS upgrade process

On the running `single-node-mgmt-cluster` run the following:

```bash
kubectl apply -f - <<'EOF'
apiVersion: fleet.cattle.io/v1alpha1
kind: GitRepo
metadata:
  name: elemental-release
  namespace: fleet-default
spec:
  repo: https://github.com/ipetrov117/elemental.git
  branch: hackweek
  paths:
    - examples/elemental/customize/phone-home-os-upgrade/fleet/release
  targets:
    - clusterName: <REPLACE_ME> # Replace with the actual cluster name as seen in Rancher
EOF
```

Deploying this resource will start the upgrade process. 

The process itself can be monitored in one of two ways:
* From Rancher by looking at the GitRepo (`Continuous Delivery -> Resources -> GitRepos -> <git_repo_name>`) resource.
* From the cluster or by looking at the `Release` resoruce directly:
   ```bash
   kubectl get release example-release -o yaml -n elemental-system
   ```
