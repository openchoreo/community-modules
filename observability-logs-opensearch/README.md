# Observability Logs Module for OpenSearch

[![Codecov](https://codecov.io/gh/openchoreo/community-modules/branch/main/graph/badge.svg?flag=observability-logs-opensearch)](https://app.codecov.io/gh/openchoreo/community-modules?flags%5B0%5D=observability-logs-opensearch)

This module collects logs using [Fluent Bit](https://fluentbit.io) and stores them in [OpenSearch](https://opensearch.org).

## Prerequisites

- [OpenChoreo](https://openchoreo.dev) must be installed with the **observability plane** enabled for this module to work.

## Installation

### Pre-requisites

1. OpenSearch setup scripts in this helm chart need admin credentials to connect to OpenSearch and configure it. OpenChoreo uses the External Secrets Operator to manage secrets. Add your OpenSearch credentials (username and password) to a secret store and use an `ExternalSecret` resource to generate a Kubernetes secret from it.
   Refer to the [secret management guide](https://openchoreo.dev/docs/platform-engineer-guide/secret-management/) for more details.
   The bundled OpenSearch also sets its admin password from this Secret on first boot, so the password must meet OpenSearch's password rules. Keep the Secret in place afterwards, since the OpenSearch pod won't start without it; changing it doesn't change the admin password.

For example, the command below pulls values from the `ClusterSecretStore` created earlier in the [OpenChoreo installation guide](https://openchoreo.dev/docs).

```bash
kubectl apply -f - <<EOF
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: opensearch-admin-credentials
  namespace: openchoreo-observability-plane
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: ClusterSecretStore
    name: default
  target:
    name: opensearch-admin-credentials
  data:
  - secretKey: username
    remoteRef:
      key: opensearch-username
      property: value
  - secretKey: password
    remoteRef:
      key: opensearch-password
      property: value
EOF
```

2. If you wish to use the Kubernetes operator-based OpenSearch version included with this Helm chart, install the operator as follows

```bash
helm repo add opensearch-operator https://opensearch-project.github.io/opensearch-k8s-operator/
helm repo update
helm upgrade --install opensearch-operator opensearch-operator/opensearch-operator \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 2.8.0 \
  --set kubeRbacProxy.image.repository=quay.io/brancz/kube-rbac-proxy \
  --set kubeRbacProxy.image.tag=v0.15.0
```

## Deploy Helm chart

Fluent Bit is enabled by default, so a single install collects logs and stores them in
OpenSearch. Every install that runs Fluent Bit must name its cluster with
`fluentBitCustomizations.clusterInstance` — see [Naming the cluster](#naming-the-cluster).

> **Note:** If you wish to use the Kubernetes operator-based OpenSearch version, add `--set openSearch.enabled=false --set openSearchCluster.enabled=true --set openSearchCluster.credentialsSecretName="opensearch-admin-credentials"` flags when installing the Helm chart. The admin password will be read from the credentials secret at install time.

```bash
helm upgrade --install observability-logs-opensearch \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-opensearch \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 0.9.0 \
  --set adapter.openSearchSecretName="opensearch-admin-credentials" \
  --set openSearchSetup.openSearchSecretName="opensearch-admin-credentials" \
  --set fluentBitCustomizations.clusterInstance=singleCluster
```

This is the **single-cluster topology**, where the observability plane runs in the same
cluster as the control-plane / data-plane / workflow-plane clusters. For separate
clusters, see [Multi-cluster topology](#multi-cluster-topology).

> **Note:** If OpenSearch is already installed by another module (e.g., `observability-tracing-opensearch`), disable it to avoid conflicts:
>
> ```bash
> helm upgrade --install observability-logs-opensearch \
>   oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-opensearch \
>   --create-namespace \
>   --namespace openchoreo-observability-plane \
>   --version 0.9.0 \
>   --set adapter.openSearchSecretName="opensearch-admin-credentials" \
>   --set openSearch.enabled=false \
>   --set openSearchSetup.openSearchSecretName="opensearch-admin-credentials" \
>   --set fluentBitCustomizations.clusterInstance=singleCluster
> ```

## Log collection

### Naming the cluster

Every install that runs Fluent Bit must name its cluster:

```bash
--set fluentBitCustomizations.clusterInstance=clusterX
```

The value is required and the chart refuses to render without it. It cannot be
defaulted: `planeID` defaults to `default` in every plane chart, so two clusters running
defaults would produce indistinguishable records, and nothing surfaces the mistake until
the second cluster exists. The collector stamps it on each record as
`openchoreo_cluster_instance`, and platform observability filters on it.

To install OpenSearch and the adapter without collecting logs in this cluster, set
`--set fluent-bit.enabled=false`; `clusterInstance` is then not needed.

`kube-system` is excluded from collection. CoreDNS, kube-proxy, the CNI and the API
server sit a layer below OpenChoreo; static pods cannot be labelled, and managed
providers reconcile that namespace anyway.

### Waiting for the index templates

Fluent Bit waits in `Init` until the `container-logs` and `audit-logs` index templates
exist in OpenSearch. The `openSearchSetup` job creates them, so without this wait the
first daily index could be created with dynamic mappings the adapter's queries don't
match. Fluent Bit can therefore be enabled in the same install as OpenSearch. See
[Fluent Bit pods stay in Init](#fluent-bit-pods-stay-in-init).

## Multi-cluster topology

In a **multi-cluster topology**, where the observability plane runs in a separate cluster
from the control-plane/ data-plane / workflow-plane clusters, you need two things:

1. **On the observability plane cluster**: expose OpenSearch through the gateway via TLS passthrough so remote fluent-bit instances can reach it.
2. **On each remote cluster**: install this chart with only fluent-bit enabled, pointed at the obs cluster's OpenSearch endpoint.

### Observability plane cluster setup

The recommended approach is the **OpenSearch Operator** (`openSearchCluster.enabled=true`), which automatically creates the TLSRoute needed for gateway passthrough. Install the operator first (see [Prerequisites](#pre-requisites)), then install the chart with:

```bash
helm upgrade --install observability-logs-opensearch \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-opensearch \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 0.9.0 \
  --set adapter.openSearchSecretName="opensearch-admin-credentials" \
  --set openSearch.enabled=false \
  --set openSearchCluster.enabled=true \
  --set openSearchCluster.credentialsSecretName="opensearch-admin-credentials" \
  --set openSearchSetup.openSearchSecretName="opensearch-admin-credentials" \
  --set fluentBitCustomizations.clusterInstance=<op-cluster-name>
```

Fluent Bit collects this cluster's own logs too. Add `--set fluent-bit.enabled=false` to
run OpenSearch and the adapter here without collecting them.

You also need TLS passthrough enabled on the observability plane gateway. When installing the `openchoreo-observability-plane` chart, include:

```yaml
gateway:
  tlsPassthrough:
    enabled: true
    hostname: "opensearch.<OBS_BASE_DOMAIN>"
```

> **Note:** If you use the helm subchart OpenSearch (`openSearch.enabled=true`) instead of the operator, the TLSRoute is not auto-generated and the `BackendConfigPolicy` on the default `opensearch` Service conflicts with TLS passthrough (causes double-TLS). You would need to create a separate passthrough Service and TLSRoute manually. The operator approach avoids this complexity.

### Remote cluster setup (control-plane / data-plane / workflow-plane clusters)

Install the chart with only fluent-bit enabled (set the `clusterInstance` accordingly):

```bash
helm upgrade --install observability-logs-opensearch \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-opensearch \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 0.9.0 \
  --set adapter.enabled=false \
  --set openSearch.enabled=false \
  --set openSearchCluster.enabled=false \
  --set openSearchSetup.enabled=false \
  --set fluentBitCustomizations.clusterInstance=clusterX \
  --set fluent-bit.openSearchHost=opensearch.<OBS_BASE_DOMAIN> \
  --set fluent-bit.openSearchPort=<gateway-tls-passthrough-port> \
  --set fluent-bit.openSearchVHost=opensearch.<OBS_BASE_DOMAIN>
```

> **Note:**
>
> - The `opensearch-admin-credentials` secret must exist on the remote cluster. If you don't have a shared secret backend, create it manually (see the [Multi-Cluster Connectivity](https://openchoreo.dev/docs/platform-engineer-guide/multi-cluster-connectivity/) guide).
> - `fluent-bit.openSearchHost` and `fluent-bit.openSearchVHost` should match the TLS passthrough hostname on the obs gateway.
> - `fluent-bit.openSearchPort` should match the passthrough listener port (commonly `11443` if the obs gateway uses non-standard ports).
> - The adapter and setup job are disabled because they only need to run on the observability plane cluster. Fluent Bit stays in `Init` until the observability plane's setup job has created the index templates.
> - On the **control plane** cluster, add `--set auditLogs.enabled=true` to also collect the audit trail. See [Enable audit log collection](#enable-audit-log-collection).

## Enable audit log collection

OpenChoreo's audit trail — who did what, from where, and whether it was allowed — is
written by `openchoreo-api` and `observer` to their container logs. This module can route
those records to an index of their own, `audit-logs-*`, so they are kept under their own
retention rather than expiring with operational logs.

Enable it alongside Fluent Bit:

```bash
helm upgrade observability-logs-opensearch \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-opensearch \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 0.9.0 \
  --reset-then-reuse-values \
  --set fluentBitCustomizations.clusterInstance=singleCluster \
  --set auditLogs.enabled=true
```

Audit records are produced by the control plane and the observability plane. In a
multi-cluster topology, Fluent Bit must therefore be running — and `auditLogs.enabled`
set — in the cluster hosting `openchoreo-api` and `observer`, which is not necessarily
the cluster hosting OpenSearch. See [Multi-cluster topology](#multi-cluster-topology) for
how to point a remote Fluent Bit at the observability plane.

### Multi-cluster audit collection

`observer` runs in the observability plane cluster and `openchoreo-api` in the control plane cluster, so both need Fluent Bit with audit enabled. Data plane and workflow plane clusters run neither producer and do not need `auditLogs.enabled`.

On the **observability plane cluster**, Fluent Bit ships to the in-cluster OpenSearch:

```bash
helm upgrade observability-logs-opensearch \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-opensearch \
  --namespace openchoreo-observability-plane \
  --version 0.9.0 \
  --reset-then-reuse-values \
  --set fluentBitCustomizations.clusterInstance=<op-cluster-name> \
  --set auditLogs.enabled=true
```

On the **control plane cluster**, install the chart with only Fluent Bit enabled, as in [Remote cluster setup](#remote-cluster-setup-control-plane--data-plane--workflow-plane-clusters), with audit enabled:

```bash
helm upgrade --install observability-logs-opensearch \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-opensearch \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 0.9.0 \
  --set adapter.enabled=false \
  --set openSearch.enabled=false \
  --set openSearchCluster.enabled=false \
  --set openSearchSetup.enabled=false \
  --set fluentBitCustomizations.clusterInstance=<cp-cluster-name> \
  --set fluent-bit.openSearchHost=opensearch.<OBS_BASE_DOMAIN> \
  --set fluent-bit.openSearchPort=<gateway-tls-passthrough-port> \
  --set fluent-bit.openSearchVHost=opensearch.<OBS_BASE_DOMAIN> \
  --set auditLogs.enabled=true
```

`auditLogs.producers` needs no per-cluster change: it matches on namespace and container name, not on the cluster. Each record carries the `openchoreo_cluster_instance` of the cluster it was collected in.

### Trusted producers

`auditLogs.producers` is an allowlist, and it is a security boundary rather than ordinary
configuration. **Each entry grants a workload the right to write into the audit trail.**

```yaml
auditLogs:
  producers:
    - producer: openchoreo-api
      namespace: openchoreo-control-plane
      container: api-server
    - producer: observer
      namespace: openchoreo-observability-plane
      container: observer
```

Each entry becomes one Fluent Bit rule that matches on the container log **filename**,
which the kubelet writes — not on anything in the log line. This is what makes the trail
trustworthy: a workload that prints

```json
{
  "level": "INFO",
  "msg": "AUDIT-LOG",
  "producer": "openchoreo-api",
  "action": "delete_project",
  "result": "success"
}
```

to its stdout produces a line that looks exactly like a real audit record, and it still
lands in `container-logs-*` and never in the audit index, because its pod is not in the
allowlist. Widening the list removes that guarantee for the workload you add.

Two consequences worth knowing before you change it:

- **The defaults assume the default release namespaces.** If you install the control
  plane or the observability plane into different namespaces, edit these entries — or
  audit collection silently stops. Nothing errors; the index simply stays empty.
- The `container` values are container names, not deployment names. The API server's
  container is `api-server`, not `openchoreo-api`.

### Configuring the audit destination

| Value                    | Default                     | Purpose                                                                     |
| ------------------------ | --------------------------- | --------------------------------------------------------------------------- |
| `auditLogs.enabled`      | `false`                     | Route audit records to their own index                                      |
| `auditLogs.indexPrefix`  | `audit-logs-`               | Index name prefix; daily indices are `audit-logs-YYYY-MM-DD`                |
| `auditLogs.producers`    | the two above               | The trusted-producer allowlist                                              |
| `auditLogs.output.host`  | `""`                        | OpenSearch to ship audit records to; empty uses `fluent-bit.openSearchHost` |
| `auditLogs.output.port`  | `fluent-bit.openSearchPort` | Port of `auditLogs.output.host`                                             |
| `auditLogs.output.vHost` | `auditLogs.output.host`     | TLS SNI hostname for `auditLogs.output.host`                                |

The index template and retention policy are applied on **every** install, whether or not
`auditLogs.enabled` is set. This is deliberate: an index created before its template gets
dynamic mappings and answers nothing, and applying the template afterwards does not
repair indices already written. Until audit is enabled they are metadata against an index
pattern that matches nothing.

The same holds for fields added to the template later. The `returned.items.name` filter
matches only records in daily indices created after the template that maps `returned`
was applied. Earlier indices still return those records, but the filter does not find
them until the field is added with `PUT <index>/_mapping` and the index is re-indexed in
place with `_update_by_query`.

#### Shipping audit records to a separate OpenSearch

By default audit records go to the same OpenSearch as the container logs. To keep the audit trail elsewhere, for example one OpenSearch that several observability planes report their audit records to, set `auditLogs.output.host`:

```bash
--set auditLogs.output.host=opensearch-audit.<BASE_DOMAIN> \
--set auditLogs.output.port=<port>
```

The port falls back to `fluent-bit.openSearchPort` and the SNI hostname to the host, and both are ignored unless the host is set. Setting the host also switches Fluent Bit to the `opensearch-audit-credentials` Secret, even if the host names the same instance, so it must exist in the release namespace with `username` and `password` keys. If it is missing, Fluent Bit logs `variable ${AUDIT_OPENSEARCH_USERNAME} is used but not set` and the destination rejects the writes. Container logs are unaffected.

Records from each cluster keep their `openchoreo_cluster_instance`, so a shared destination can still tell the clusters apart.

This chart only ships records to that OpenSearch. It does not configure it, and the adapter keeps reading audit logs from the in-cluster `opensearch` Service. Apply the audit index template and retention policy on the destination before enabling this. Otherwise the first `audit-logs-*` index gets dynamic mappings, as described above.

### Retention

```bash
--set openSearchSetup.dataRetentionTime.auditLogs=365d
```

Audit defaults to **365 days**, against 30 for container logs and Kubernetes events.
Needing a different retention is the reason audit is a separate stream rather than a
filter over the container logs, so the two are not expected to match. Changing the value
and upgrading reconciles the policy onto the indices that already exist.

## Upgrading to OpenSearch 3.9.0

Module versions 0.5.5, 0.6.1, 0.7.1, 0.8.1 and later bundle OpenSearch 3.9.0. Earlier versions, including 0.6.0, 0.7.0 and 0.8.0, bundle 3.3.0. Before the first upgrade to a version with 3.9.0:

- **Take a snapshot of OpenSearch.** Once OpenSearch 3.9.0 has opened the data, it cannot be rolled back to 3.3.0; `helm rollback` succeeds but OpenSearch fails to start. Restoring a [snapshot](https://docs.opensearch.org/latest/tuning-your-cluster/availability-and-recovery/snapshots/index/) is the only way back. For the same reason, never move from a version with 3.9.0 to one with 3.3.0: from 0.5.5, 0.6.1 or 0.7.1, upgrade to 0.6.1, 0.7.1, 0.8.1 or later, not to 0.6.0, 0.7.0 or 0.8.0.
- **Expect OpenSearch to restart.** With the subchart OpenSearch (`openSearch.enabled=true`), its single pod restarts, and logs written while it is down (about 20 seconds) are dropped. With the operator (`openSearchCluster.enabled=true`), the operator upgrades the nodes one at a time and then restarts the data nodes once more. OpenSearch 3.9.0 uses about twice the CPU of 3.3.0 while starting, so upgrade when the nodes have spare CPU.

> **Note:**
>
> - Upgrade with `--reset-then-reuse-values` (Helm 3.14 or later), as in the commands above. `--reuse-values` keeps the previous chart's defaults, so OpenSearch stays on 3.3.0, and when upgrading from a version with Fluent Bit 4.x, Fluent Bit 5.x is probed on a readiness path it no longer serves. The chart refuses to render in that case.
> - With Helm 4 and the operator-based OpenSearch, add `--server-side=false`. The operator updates fields of the `OpenSearchCluster` resource after it is created, and Helm 4's server-side apply rejects any upgrade that sets them again.

## Upgrading from 0.8.x

0.9.0 maps the Resource labels of Kubernetes events (`openchoreo.dev/resource` and `openchoreo.dev/resource-uid`). Daily indices created after the upgrade get these fields from the index template. Existing `k8s-events-*` indices, including the index for the day of the upgrade, keep the 0.8.x mapping, so events written to them can't be filtered by Resource.

To filter events by Resource from the day of the upgrade, add the fields to the existing indices after the `helm upgrade` to 0.9.0:

```bash
./scripts/upgrade-to-0-9.sh
```

Events written before the fields are added stay out of Resource-scoped queries until their indices reach the end of their retention period.

## Upgrading from 0.7.x

0.8.0 maps the release line labels of Kubernetes events and the release line of audit records. Daily indices created after the upgrade get these fields from the index templates. Existing `k8s-events-*` and audit indices, including the indices for the day of the upgrade, keep the 0.7.x mapping, so records written to them can't be filtered by release line. Records written before the upgrade carry no release line, so no action is needed for them.

To filter records by release line from the day of the upgrade, add the fields to the existing indices after the `helm upgrade` to 0.8.0, before creating release lines:

```bash
./scripts/upgrade-to-0-8.sh
```

If you set `auditLogs.indexPrefix`, pass the same prefix to the script:

```bash
AUDIT_INDEX_PREFIX=<your-prefix> ./scripts/upgrade-to-0-8.sh
```

## Upgrading from 0.5.x

0.6.0 maps `kubernetes.labels` as a `flat_object`, so every pod label is searchable, and
maps `openchoreo_cluster_instance`. Daily indices created after the upgrade get this
mapping from the index template. Existing `container-logs-*` indices, including the index
for the day of the upgrade, keep the 0.5.x mapping.

**No action is needed for existing logs to stay queryable.** Component, project and
workflow logs and log alerts only use fields that the 0.5.x mapping already indexes, so
they work across old and new indices. On indices that keep the 0.5.x mapping, the
platform logs endpoint has these limits:

- Label filters only match the labels that 0.5.x indexed: `openchoreo.dev/component-uid`, `openchoreo.dev/environment-uid`, `openchoreo.dev/project-uid`, `openchoreo.dev/namespace`, `openchoreo.dev/component`, `openchoreo.dev/environment`, `openchoreo.dev/project`, `build-name`, `target`, `uuid`, `version` and `version_id`. Filters on any other label return no records from these indices.
- Cluster instance filters return no records from these indices, and the `clusterInstance` filter values do not include them. Records written before the upgrade do not carry `openchoreo_cluster_instance`, so rebuilding cannot add it to them.

These limits go away on their own as old indices reach the end of their retention period.

### Rebuilding existing indices (optional)

To filter logs written before the upgrade on any label through the platform logs endpoint,
rebuild the existing indices on the 0.6.0 mapping. After the `helm upgrade` to 0.6.0 and
the setup job has completed, run:

```bash
./scripts/upgrade-to-0-6.sh
```

The script rebuilds each index under its own name through a temporary
`migrate-0-6-<index>` copy. It is safe to re-run and resumes an interrupted run. Before running it:

- **Each day's logs are unavailable to all queries while that day's index is being rebuilt.** This includes component and project logs. Other days stay queryable, and the unavailable period for an index grows with its size.
- Today's index is skipped because Fluent Bit is still writing to it. Run the script again the next day to rebuild it.
- A rebuilt index gets a new creation date, so ISM keeps it up to one retention period longer than usual.
- OpenSearch needs free disk space for a second copy of the largest index.

## Applying Fluent Bit configuration changes

Fluent Bit reads its configuration from the `fluent-bit` ConfigMap rendered by this chart, and only
at startup. A `helm upgrade` that changes it, for example setting `auditLogs.enabled`, editing
`auditLogs.producers` or changing the output settings, updates the ConfigMap but does not restart
the Fluent Bit pods, so they keep running the previous configuration. Restart the DaemonSet after
such an upgrade, in every cluster where the release was upgraded:

```bash
kubectl rollout restart daemonset/fluent-bit -n openchoreo-observability-plane
```

The same applies after the `opensearch-admin-credentials` Secret changes, because Fluent Bit reads
the credentials into its environment at startup. The adapter restarts on its own when its
configuration changes.

## Troubleshooting

### Fluent Bit pods stay in Init

The `wait-for-index-template` init container polls `https://<openSearchVHost>:<openSearchPort>/_index_template/<name>` (connecting to `openSearchHost`) until each template in `fluent-bit.waitForIndexTemplate.templateNames` exists. Check its logs:

```bash
kubectl logs -n openchoreo-observability-plane <fluent-bit-pod> -c wait-for-index-template
```

If it keeps printing `Waiting for OpenSearch index template ...`, check, in order:

- the `opensearch-setup-logs-<revision>` job on the observability plane completed;
- `fluent-bit.openSearchHost`/`Port`/`VHost` are reachable from the node;
- `fluent-bit.waitForIndexTemplate.credentialsSecretName` (default `opensearch-admin-credentials`) holds valid credentials. A 401 from the setup job means OpenSearch first booted with another password (older chart versions always used `ThisIsTheOpenSearchPassword1`);
- the host actually carries every name in `fluent-bit.waitForIndexTemplate.templateNames`. An OpenSearch provisioned outside this chart may have no `audit-logs` template, in which case drop that name from the list.

If the templates are managed elsewhere and their ordering is guaranteed by something else, set `fluent-bit.waitForIndexTemplate.enabled=false` — but see [Waiting for the index templates](#waiting-for-the-index-templates) for what that gives up.

### Observer returns no logs

If Fluent Bit is shipping and `container-logs-*` is filling but Observer queries come back empty, the index was likely created before `openSearchSetup` applied its template — so it has dynamic mappings that don't match what the adapter queries. Fluent Bit waits for the template, but an index created before that (or with `fluent-bit.waitForIndexTemplate.enabled=false`) keeps its mappings. Delete the index and let Fluent Bit recreate it:

```bash
kubectl exec -n openchoreo-observability-plane opensearch-master-0 \
  -- curl -ksu admin:<password> -X DELETE 'https://localhost:9200/container-logs-*'
```

Only logs written after the deletion will appear (Fluent Bit's tail cursor persists at `/var/lib/fluent-bit/db/tail-container-logs.db`). Generate fresh traffic, or remove that DB and restart the DaemonSet to backfill.

### Audit queries return nothing, but the index is filling

Same cause as above, and the same fix with the audit pattern: an `audit-logs-*` index
created before `openSearchSetup` applied its template carries dynamic mappings instead of
the declared ones, so filters match nothing.

```bash
kubectl exec -n openchoreo-observability-plane opensearch-master-0 \
  -- curl -ksu admin:<password> -X DELETE 'https://localhost:9200/audit-logs-*'
```

**Deleting an audit index destroys audit records.** Unlike container logs, they are not
regenerated by fresh traffic — only new activity is recorded. Confirm the index really is
mis-mapped before deleting it, by checking that the mapping declares the audit fields:

```bash
kubectl exec -n openchoreo-observability-plane opensearch-master-0 \
  -- curl -ksu admin:<password> 'https://localhost:9200/audit-logs-*/_mapping?pretty'
```

### No audit records are collected at all

The index stays empty and nothing errors. In order of likelihood:

1. `auditLogs.enabled` is not set in the cluster where `openchoreo-api` and `observer`
   run. In a multi-cluster install this is the control plane cluster, not the one running
   OpenSearch.
2. The control plane or observability plane is installed into a non-default namespace, so
   no `auditLogs.producers` entry matches. Compare the entries against the pods'
   **namespace** and **container** names.
3. Audit publishing is disabled on the producer itself. That is configured in the
   OpenChoreo control plane and observability plane charts, not here.
4. `auditLogs.output.host` is set but the `opensearch-audit-credentials` Secret is missing. Fluent Bit logs `variable ${AUDIT_OPENSEARCH_USERNAME} is used but not set` at startup.
5. Audit was enabled with `helm upgrade` but Fluent Bit was not restarted, so it still runs
   the configuration without the audit rules. See
   [Applying Fluent Bit configuration changes](#applying-fluent-bit-configuration-changes).

Check what the collector is doing — the audit rules appear as their own emitters:

```bash
kubectl exec -n openchoreo-observability-plane ds/fluent-bit \
  -- curl -s localhost:2020/api/v1/metrics | grep audit_emitter
```

## Dependencies

Bundled upstream Helm charts:

| Chart      | Repository                                        |
| ---------- | ------------------------------------------------- |
| opensearch | https://opensearch-project.github.io/helm-charts/ |
| fluent-bit | https://fluent.github.io/helm-charts              |

## Compatibility

> **Note:** The Helm chart versions specified in the installation commands above are for the latest module version compatible with the development version of OpenChoreo. Refer to the compatibility table below to determine the appropriate module version for your OpenChoreo installation.

| OpenChoreo Version | Module Version |
| ------------------ | -------------- |
| v1.4.0 and later   | 0.8.x, 0.9.x   |
| v1.3.x             | 0.6.x, 0.7.x   |
| v1.2.x             | 0.5.x          |
| v1.1.x             | 0.4.x          |
| v1.0.x             | 0.3.x          |
