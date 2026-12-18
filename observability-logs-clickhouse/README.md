# Observability Logs Module for ClickHouse

[![Codecov](https://codecov.io/gh/openchoreo/community-modules/branch/main/graph/badge.svg?flag=observability-logs-clickhouse)](https://app.codecov.io/gh/openchoreo/community-modules?flags%5B0%5D=observability-logs-clickhouse)

This module collects container logs with the [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/) and stores them in [ClickHouse](https://clickhouse.com). It works with [ClickHouse Cloud](https://clickhouse.com/cloud) and with a ClickHouse server you run yourself. It does not install ClickHouse.

| Capability                                        | Supported |
| ------------------------------------------------- | --------- |
| Component, workflow and Resource logs             | Yes       |
| Component release lines                           | Yes       |
| Platform logs and their filter values             | Yes       |
| Log alert rules                                   | Yes       |
| Kubernetes events                                 | No        |
| Audit logs                                        | No        |

## How it works

- **Collector**: a DaemonSet that reads the pod logs of each node, adds the pod's labels, and writes to ClickHouse.
- **Setup job**: creates the database and tables before each install and upgrade.
- **Adapter**: answers the observer's log queries, and evaluates the alert rules. ClickHouse has no alerting of its own.

## Prerequisites

- [OpenChoreo](https://openchoreo.dev) must be installed with the **observability plane** enabled for this module to work. The observer reaches this module's adapter at `http://logs-adapter:9098`, which is the default value of `observer.logsAdapter.url` in the `openchoreo-observability-plane` helm chart, so no change to the observability plane is needed unless that value was overridden. Only one logs module can be installed in an observability plane, because they all provide that Service.
- A ClickHouse service that the cluster can reach. For ClickHouse Cloud, add the cluster's egress addresses to the service's IP access list. The module connects with SQL and creates its own tables, so a fully managed ClickHouse Observability service, which is reached through an OpenTelemetry endpoint and an API key, cannot be used.

## Installation

### Create a ClickHouse user

Run this in the ClickHouse Cloud SQL console, or with `clickhouse client`, as an administrator:

```sql
CREATE USER openchoreo IDENTIFIED BY '<password>';
GRANT CREATE DATABASE, CREATE TABLE, ALTER TABLE, SELECT, INSERT ON openchoreo.* TO openchoreo;
```

A server you run yourself can also require a grant for each table engine, depending on its `table_engines_require_grant` setting. If the setup job fails with `ACCESS_DENIED` for a table engine, run this too. ClickHouse Cloud does not accept this statement:

```sql
GRANT TABLE ENGINE ON MergeTree, TABLE ENGINE ON ReplacingMergeTree TO openchoreo;
```

### Create the credentials Secret

OpenChoreo uses the External Secrets Operator to manage secrets. Add the user name and password to your secret store, and use an `ExternalSecret` to generate a Kubernetes Secret named `clickhouse-credentials` from it. Refer to the [secret management guide](https://openchoreo.dev/docs/platform-engineer-guide/secret-management/) for more details.

For example, the commands below add the credentials to OpenBao and pull them from the `ClusterSecretStore` created in the [OpenChoreo installation guide](https://openchoreo.dev/docs).

```bash
kubectl exec -it -n openbao openbao-0 -- \
    bao kv put secret/clickhouse-credentials \
    username='openchoreo' \
    password='YOUR_PASSWORD'
```

```bash
kubectl apply -f - <<EOF
apiVersion: external-secrets.io/v1
kind: ExternalSecret
metadata:
  name: clickhouse-credentials
  namespace: openchoreo-observability-plane
spec:
  refreshInterval: 1h
  secretStoreRef:
    kind: ClusterSecretStore
    name: default
  target:
    name: clickhouse-credentials
  data:
    - secretKey: username
      remoteRef:
        key: clickhouse-credentials
        property: username
    - secretKey: password
      remoteRef:
        key: clickhouse-credentials
        property: password
EOF
```

### Single-cluster topology

```bash
helm upgrade --install observability-logs-clickhouse \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-clickhouse \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 0.0.0-latest-dev \
  --set clickhouse.endpoint=https://<service>.<region>.<provider>.clickhouse.cloud:8443 \
  --set collectorCustomizations.clusterInstance=<cluster-name>
```

`clickhouse.endpoint` is the address of your ClickHouse service:

| ClickHouse                        | Example                                                        |
| --------------------------------- | -------------------------------------------------------------- |
| ClickHouse Cloud                  | `https://<service>.<region>.<provider>.clickhouse.cloud:8443`  |
| Your own server, in the cluster   | `http://<service>.<namespace>.svc.cluster.local:8123`          |
| Your own server, native protocol  | `clickhouse://<host>:9000`, or `clickhouse://<host>:9440?secure=true` with TLS |

> **Note:** `collectorCustomizations.clusterInstance` names the cluster the records were collected from, and is stored with every record. Pick a value that is unique across the clusters reporting to this observability plane.

### Multi-cluster topology

Every cluster writes to ClickHouse directly, so nothing has to be exposed through the observability plane gateway.

1. On the **observability plane cluster**, install the chart as above. Add `--set opentelemetry-collector.enabled=false` if you do not want that cluster's own logs.
2. On **each data plane and workflow plane cluster**, create the `clickhouse-credentials` Secret and install only the collector:

```bash
helm upgrade --install observability-logs-clickhouse \
  oci://cr.openchoreo.dev/openchoreo/helm-charts/observability-logs-clickhouse \
  --create-namespace \
  --namespace openchoreo-observability-plane \
  --version 0.0.0-latest-dev \
  --set adapter.enabled=false \
  --set setup.enabled=false \
  --set clickhouse.endpoint=https://<service>.<region>.<provider>.clickhouse.cloud:8443 \
  --set collectorCustomizations.clusterInstance=<cluster-name>
```

Set the same `clickhouse.database` and `clickhouse.logsTable` on every cluster if you change them. The collector only needs `SELECT` and `INSERT`, so you can give the remote clusters a user of their own without the other grants.

## Configuration

| Value                                       | Default           | Purpose                                                             |
| ------------------------------------------- | ----------------- | ------------------------------------------------------------------- |
| `clickhouse.endpoint`                       | `""`              | URL of the ClickHouse service. Required                             |
| `clickhouse.database`                       | `openchoreo`      | Database for the tables                                             |
| `clickhouse.logsTable`                      | `otel_logs`       | Table for the logs                                                  |
| `clickhouse.alertRulesTable`                | `log_alert_rules` | Table for the alert rules                                           |
| `clickhouse.credentialsSecret`              | see `values.yaml` | Secret with the ClickHouse user, for the adapter and the setup job  |
| `collectorCustomizations.clusterInstance`   | `""`              | Name of this cluster. Required when the collector is enabled        |
| `collectorCustomizations.excludeNamespaces` | `[kube-system]`   | Kubernetes namespaces whose logs are not collected                  |
| `setup.logsRetentionDays`                   | `30`              | Days to keep logs, from 1 to 3650                                   |
| `adapter.logLevel`                          | `INFO`            | `DEBUG` also logs the SQL of each query, without the values         |

The collector reads its configuration at startup only, and a `helm upgrade` that changes it does not restart the pods. Restart them after changing a `clickhouse.*` or `collectorCustomizations.*` value, or the Secret:

```bash
kubectl rollout restart daemonset/logs-collector-clickhouse-agent -n openchoreo-observability-plane
```

The adapter also reads the Secret at startup only. After changing the user or the password, wait until the Secret has the new values, then restart the adapter too, on the cluster that runs it:

```bash
kubectl rollout restart deployment/logs-adapter-clickhouse -n openchoreo-observability-plane
```

## Things to know

- **An idle ClickHouse Cloud service stays awake.** The collector writes whenever pods log, and the adapter reads the alert rules every 10 seconds, so a service used by this module does not scale to zero.
- **Log levels are derived from the message text** when a record is stored, using the first of `error`, `fatal`, `severe`, `warn`, `info` and `debug` that it contains, in that order. Other messages are `INFO`.
- **Search is case-sensitive** and matches the text exactly as given, without wildcards. The same goes for the query of an alert rule.
- **Alerts repeat** at each interval while the condition is met. After the adapter restarts, the last alert can be sent once more with the same timestamp. If ClickHouse or the observer is unreachable, missed alerts are sent once it is back, for the last hour or one interval, whichever is longer. Restarting the adapter or changing a rule in the meantime drops the older ones. Windows and intervals must be at least one minute.
- **Logs wait on the node** while ClickHouse is unreachable, and reading pauses once the queue is full. Logs that the kubelet rotates away during a long outage are lost.
- **A server you run yourself has to be a single server.** The setup job creates `MergeTree` tables on the server it connects to. On a ClickHouse cluster with several replicas or shards, the tables and the logs would not be copied to the other servers. ClickHouse Cloud replicates them itself.
- **Use a table of its own.** The setup job does not change a table that exists already, and the adapter needs columns that a table created by the OpenTelemetry Collector or ClickStack does not have.

## Querying the logs yourself

The logs table has the layout of the OpenTelemetry Collector's ClickHouse exporter, so tools that read it, such as ClickStack, work with it. Pod labels are in `ResourceAttributes` under `k8s.pod.label.`. The columns below are computed for filtering. They are not part of `SELECT *`, so name them:

```sql
SELECT Timestamp, Level, PodName, Body
FROM openchoreo.otel_logs
WHERE Timestamp > now() - INTERVAL 1 HOUR
  AND Namespace = 'default'   -- OpenChoreo namespace
  AND Level = 'ERROR'
ORDER BY Timestamp DESC
LIMIT 100;
```

Computed columns: `Level`, `ClusterInstance`, `PodNamespace`, `PodName`, `ContainerName`, `Namespace`, `ProjectUid`, `EnvironmentUid`, `ComponentUid`, `ReleaseLineUid`, `ReleaseLineComponentUid`, `ResourceUid` and `WorkflowRun`.

## Development

`make unit-test` needs nothing else. The integration tests create and drop databases of their own named `openchoreo_test_*` on a ClickHouse server:

```bash
CLICKHOUSE_TEST_ENDPOINT=http://localhost:8123 make integration-test
```

## Dependencies

Bundled upstream Helm charts:

| Chart                   | Repository                                                 |
| ----------------------- | ---------------------------------------------------------- |
| opentelemetry-collector | https://open-telemetry.github.io/opentelemetry-helm-charts |

## Compatibility

> **Note:** The Helm chart versions specified in the installation commands above are for the latest module version compatible with the development version of OpenChoreo. Refer to the compatibility table below to determine the appropriate module version for your OpenChoreo installation.

| OpenChoreo Version | Module Version |
| ------------------ | -------------- |
| v1.4.0 and later   | 0.1.x          |
| v1.3.x             | 0.1.x          |

Component release lines and Resource logs need OpenChoreo v1.4.0 or later.
