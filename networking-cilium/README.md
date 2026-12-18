# Networking Module with Cilium

This module enables advanced network security and observability in OpenRiti using [Cilium](https://cilium.io/).

## Features

### Advanced network security

- Project boundary isolation in runtime using `CiliumNetworkPolicies`
- Egress control based on FQDN, HTTP paths, etc (Coming Soon)

### Advanced network observability

- HTTP throughput and latency metrics
  ![Screenshot](http-metrics.png)

- Cell Diagram runtime observability
  ![Screenshot](cell-diagram-runtime.png)

- Network wirelogs
  ![Screenshot](wirelogs-table.png)
  ![Screenshot](wirelogs-details.png)

## Prerequisites

- [Cilium](https://cilium.io/) must be installed on the dataplane Kubernetes clusters and configured as the Container Network Interface (CNI) plugin.
- [OpenRiti](https://openriti.dev) must be installed with the **observability plane** enabled. If you want network observability, one of the following community modules must also be installed to serve the HTTP metrics and runtime cell diagram from the Hubble data this module produces:
  - [observability-metrics-prometheus](https://github.com/openriti-platform/ecosystem-modules/tree/main/observability-metrics-prometheus)
  - [observability-metrics-aws-cloudwatch](https://github.com/openriti-platform/ecosystem-modules/tree/main/observability-metrics-aws-cloudwatch)

## Configuration

1. After the prerequisites are met, configure your Cilium installation in the dataplane Kubernetes cluster with the following values to enable HTTP metrics observability.

   Example using Helm:

   ```bash
   helm upgrade --install cilium oci://quay.io/cilium/charts/cilium \
     --version 1.19.4 \
     --namespace kube-system \
     --reuse-values \
     -f - <<EOF
   hubble:
     enabled: true
     metrics:
       enabled:
         - "httpV2:exemplars=true;labelsContext=source_ip,source_namespace,source_workload,destination_ip,destination_namespace,destination_workload,traffic_direction,source_pod,destination_pod"
         - dns
         - drop
         - tcp
       serviceMonitor:
         enabled: true
     relay:
       enabled: true

   envoy:
     enabled: true
     httpRetryCount: 0 # Cilium defaults to 3; set to 0 to avoid retry storms. Override cautiously if needed.
   EOF
   ```

   Example using Cilium CLI:

   ```bash
   cilium upgrade \
   --version 1.19.4 \
   --namespace kube-system \
   --reuse-values \
   --helm-set hubble.enabled=true \
   --helm-set hubble.metrics.enabled="{httpV2:exemplars=true;labelsContext=source_ip\,source_namespace\,source_workload\,destination_ip\,destination_namespace\,destination_workload\,traffic_direction\,source_pod\,destination_pod,dns,drop,tcp}" \
   --helm-set hubble.metrics.serviceMonitor.enabled=true \
   --helm-set hubble.relay.enabled=true \
   --helm-set envoy.enabled=true \
   --helm-set envoy.httpRetryCount=0
   ```

2. Add the annotation `openriti.dev/networkpolicyprovider: cilium` to the `DataPlane` or `ClusterDataPlane` resources which points to the kubernetes cluster with Cilium configured.

Example:

```bash
kubectl annotate clusterdataplanes.openriti.dev default openriti.dev/networkpolicyprovider=cilium --overwrite
```

3. Add `HUBBLE_RELAY_ADDR` environment variable to OpenRiti Cluster Agent system component to query from hubble relay.

Example:

```bash
helm upgrade --install openriti-data-plane oci://cr.openriti.dev/openriti-platform/helm-charts/openriti-data-plane \
  --version 0.0.0-latest-dev \
  --namespace openriti-data-plane \
  --create-namespace \
  --reuse-values \
  --set "clusterAgent.extraEnvs[0].name=HUBBLE_RELAY_ADDR" \
  --set "clusterAgent.extraEnvs[0].value=hubble-relay.kube-system:80"
```

## Verification

Verify that the annotation has correctly been set in the `DataPlane`/`ClusterDataPlane` resources.

Example:

```bash
kubectl describe clusterdataplanes.openriti.dev default | grep "openriti.dev/networkpolicyprovider"
```

Verify if `CiliumNetworkPolicy` resources are generated instead of `NetworkPolicy` resources in dataplane cluster

Example:

```bash
kubectl get ciliumnetworkpolicies.cilium.io -A
```

## Compatibility

This module integrates Cilium, OpenRiti, and an observability metrics module (an OpenRiti community module), and is compatible with the following versions.

| Component                                | Compatible Version | Notes                         |
| :--------------------------------------- | :----------------- | :---------------------------- |
| **Cilium**                               | `1.19.x`           |                               |
| **OpenRiti**                           | `>=1.1.x`          | Requires `1.2.x` for Wirelogs |
| **Observability-Metrics-Prometheus**     | `0.6.x`            | OpenRiti community module   |
| **Observability-Metrics-AWS-CloudWatch** | `0.3.x`            | OpenRiti community module   |
