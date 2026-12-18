# Autoscaling with KEDA

This module scales OpenRiti components on demand with [KEDA](https://keda.sh). An HTTP service can drop to zero replicas while it's idle and wake up on the first request. The KEDA HTTP Add-on interceptor holds that request while a pod starts, so nothing gets dropped, and in-cluster service-to-service calls wake the service the same way. Workers scale on cron or queue triggers instead. You get all of this by attaching the `keda-scaling` trait to a plain service or worker component and setting a few parameters.

The module is just the OpenRiti glue: a `ClusterTrait` that renders the right KEDA objects, RBAC so the data-plane cluster-agent can manage them, and a multi-port Service that lets in-cluster calls wake a sleeping service. KEDA core and the KEDA HTTP Add-on come from their own upstream Helm charts (see Install below). The module ships no component types of its own. Add `keda-scaling` to the `allowedTraits` of whatever `service`/`web-application`/`worker` types your platform already runs (a one-line patch, Install step 3) and attach the trait to a component.

## How it works

Attach the `keda-scaling` trait to a component and it renders the right KEDA objects. Detach it and they're gone. Attaching is the on/off switch, there's no separate flag to set. The trait definition lives on the control plane, and the cluster-agent applies whatever it renders onto the data plane:

![What the keda-scaling trait renders in each mode](keda-overview.svg)

| Mode | When | What KEDA creates |
|------|------|-------------------|
| **HTTP** | service or web-application with one external HTTP endpoint, no `trigger.type` | `InterceptorRoute` + companion `ScaledObject`; gateway and in-cluster traffic both wake the component |
| **Trigger** | any component with `trigger.type` set | `ScaledObject` with that trigger (cron, kafka, rabbitmq, …) |

### Waking a sleeping service

In HTTP mode the component scales to zero when idle, and the first request wakes it, whichever way it arrives. Gateway traffic reaches the interceptor because the trait repoints the external `HTTPRoute` at it. In-cluster calls reach it because the component's Service becomes an ExternalName alias for the interceptor. Either way the interceptor holds the request while a pod starts, then forwards it:

![How a request wakes a scaled-to-zero service](keda-http-flow.svg)

The trait assumes every data plane it targets runs KEDA. Mixed fleets, where only some data planes run KEDA, are a separate design still being worked out; for now keep the data planes a component promotes across identical.

You need OpenRiti v1.4.0 or later. For OpenRiti v1.2.x and v1.3.x, see [Compatibility](#compatibility). For the architecture, tuning, and extension details, see [CONFIGURATION.md](./CONFIGURATION.md).

## Prerequisites

- An OpenRiti v1.4.0+ control plane and data plane, or the older trait in [Compatibility](#compatibility) for v1.2.x and v1.3.x. For a fresh local cluster, follow the [single-cluster k3d guide](https://github.com/openriti-platform/openriti/blob/main/install/k3d/single-cluster/README.md) through step 5.
- `kubectl`, `helm`, `jq`, `yq`, and access to the cluster.
- The data-plane gateway needs to be kgateway, which is the OpenRiti default. For other Gateway API implementations, see [CONFIGURATION.md](./CONFIGURATION.md).

## Install

### 1. Install KEDA core, then the HTTP Add-on

KEDA's CRDs have to be established before the HTTP Add-on's resources are applied, so install them as two separate releases.

```bash
helm repo add kedacore https://kedacore.github.io/charts && helm repo update kedacore

# KEDA core
helm upgrade --install keda kedacore/keda --version 2.20.1 \
  --namespace keda --create-namespace
kubectl wait --for=condition=Established \
  crd/scaledobjects.keda.sh crd/triggerauthentications.keda.sh --timeout=120s
kubectl wait --for=condition=Available deployment/keda-operator -n keda --timeout=180s

# KEDA HTTP Add-on (interceptor + scaler)
helm upgrade --install keda-add-ons-http kedacore/keda-add-ons-http --version 0.14.1 \
  --namespace keda \
  --set 'additionalLabels.openriti\.dev/system-component=keda-http-addon'
kubectl wait --for=condition=Established crd/interceptorroutes.http.keda.sh --timeout=120s
```

> Don't skip the `additionalLabels` flag. OpenRiti renders a NetworkPolicy for each component that only admits traffic from the same namespace or from pods carrying the `openriti.dev/system-component` label. Without the label, on any cluster whose CNI enforces NetworkPolicy (k3s and k3d included), the interceptor's forwarded requests get dropped silently and every request times out with a 504, even though the wake-up itself worked.

### 2. Apply the trait and data-plane resources

```bash
kubectl apply --server-side -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/keda-scaling-trait.yaml

kubectl apply \
  -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/cluster-agent-keda-rbac.yaml \
  -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/keda-interceptor-multiport.yaml
```

### 3. Enable the trait on your component types

Add `keda-scaling` to `allowedTraits` on the component types you use. You don't need to delete or recreate any components, the change takes effect right away:

```bash
kubectl patch clustercomponenttype <your-type> --type=json \
  -p '[{"op":"add","path":"/spec/allowedTraits/-","value":{"kind":"ClusterTrait","name":"keda-scaling"}}]'
```

The patch adds the trait to whatever your live type already is, so it never drifts from your platform's defaults. [CONFIGURATION.md](./CONFIGURATION.md) covers the shape a component type has to have for the HTTP scaling path to work.

### 4. Verify

```bash
kubectl rollout status deploy/keda-add-ons-http-interceptor -n keda --timeout=180s
kubectl rollout status deploy/keda-add-ons-http-external-scaler -n keda --timeout=180s

kubectl get clustertrait keda-scaling
kubectl get clustercomponenttype service web-application worker \
  -o jsonpath='{range .items[*]}{.metadata.name}{": "}{.spec.allowedTraits[*].name}{"\n"}{end}'
kubectl get clusterrolebinding openriti-cluster-agent-keda

# Non-empty Endpoints means the interceptor multiport Service is working:
kubectl get endpoints keda-add-ons-http-interceptor-multiport -n keda
```

## Quick start

### HTTP service that scales to zero

```bash
kubectl apply -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/samples/http-service.yaml
```

Find the workload namespace OpenRiti created. Re-run it if the output is empty, it shows up once the ReleaseBinding has rendered:

```bash
WL_NS=$(kubectl get ns -o name | sed 's|namespace/||' | grep '^dp-default-default-development')
echo "$WL_NS"
```

Watch it scale to zero. This happens once no request has arrived for the full request-rate window (1 minute by default) plus the sample's `cooldownPeriod: 30`, so roughly 90 seconds after the last request:

```bash
kubectl get deploy -n "$WL_NS" -w        # replicas -> 0, then Ctrl-C
```

Hit it, and the interceptor holds the request while it wakes a pod:

```bash
curl http://development-default.openritiapis.localhost:19080/greeter-http/
# Hello from OpenRiti Autoscaling with KEDA!
```

```bash
kubectl get deploy -n "$WL_NS"           # replicas back to 1 right after the request
```

The very first cold start after you deploy can be slow, or return a 504 while KEDA registers the new scaler. Just retry once. After that, cold starts take about 2 to 4 seconds, and the trait sets a 120s route timeout so the gateway holds the request while the pod comes up.

### HTTP web application that scales to zero

```bash
kubectl apply -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/samples/http-webapp.yaml
```

Find its generated hostname and call the root path:

```bash
WL_NS=$(kubectl get ns -o name | sed 's|namespace/||' | grep '^dp-default-default-development')
WEBAPP_HOST=$(kubectl get httproute -n "$WL_NS" \
  -l openriti.dev/component=keda-webapp,openriti.dev/endpoint-visibility=external \
  -o jsonpath='{.items[0].spec.hostnames[0]}')
curl "http://$WEBAPP_HOST:19080/"
```

### Cron worker that scales to zero

```bash
kubectl apply -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/samples/cron-worker.yaml
```

The worker runs at 1 replica inside its cron window (`03:00–04:00 UTC` in the sample) and sits at zero the other 23 hours. So right after you apply it, you see the scaled-to-zero state:

```bash
WL_NS=$(kubectl get ns -o name | sed 's|namespace/||' | grep '^dp-default-default-development')
kubectl get scaledobject -n "$WL_NS"
kubectl get deploy -n "$WL_NS"
```

To prove scaling quickly, edit the component's `trigger.metadata.start`/`end` to a window that starts a couple of minutes from now and watch the Deployment go `0 -> 1 -> 0`. Swap `type`/`metadata` for any [KEDA scaler](https://keda.sh/docs/latest/scalers/) you like (`rabbitmq`, `kafka`, `prometheus`, and so on).

## Usage

Attach the trait under `spec.traits` on your component:

```yaml
spec:
  componentType:
    kind: ClusterComponentType
    name: deployment/service          # or deployment/worker
  traits:
    - kind: ClusterTrait
      name: keda-scaling
      instanceName: keda-scaling
      parameters:
        minReplicas: 0
        maxReplicas: 5
        cooldownPeriod: 300           # seconds idle before scaling down
        trigger:                      # omit for HTTP services; required for workers
          type: cron
          metadata:
            timezone: "Etc/UTC"
            start: "0 8 * * *"
            end: "0 20 * * *"
            desiredReplicas: "1"
```

Platform engineers can override `minReplicas`, `maxReplicas`, and `cooldownPeriod` per environment from the `ReleaseBinding`, for example to never scale to zero in production. See [per-environment overrides](./CONFIGURATION.md#per-environment-overrides).

The full parameter reference, tuning notes (request rate vs. concurrency), extension points, architecture, and troubleshooting all live in [CONFIGURATION.md](./CONFIGURATION.md).

## Composing with an API gateway trait

`keda-scaling` can share a component with an edge API-management trait such as `api-management` (from the `gateway-wso2-api-platform` module), so one service gets both scale-to-zero and API management. Put the API-gateway trait before `keda-scaling` in `spec.traits`. The gateway trait then takes over the external route while keda keeps its in-cluster wake wiring, so scale-to-zero and the gateway's policies both keep working. The reverse order fails to render. How the deferral works is covered in [CONFIGURATION.md](./CONFIGURATION.md#composing-with-an-api-gateway-trait).

## Limitations

- One external HTTP endpoint per service. The interceptor routes by `Host` only (it strips the port first), and an ExternalName alias can't remap ports. See CONFIGURATION.md for the reasoning.
- The HTTP path is kgateway-specific. It uses `gateway.kgateway.dev/Backend`, so you'll need to adapt it for other Gateway API implementations per CONFIGURATION.md.
- It doesn't mix with HPA traits. Both want to own the Deployment's replica count, so don't attach both to the same component.

## Uninstall

```bash
# Detach the trait from your components first (remove the keda-scaling entry from
# spec.traits), then:
kubectl delete \
  -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/keda-interceptor-multiport.yaml \
  -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/cluster-agent-keda-rbac.yaml \
  -f https://raw.githubusercontent.com/openriti-platform/community-modules/main/autoscaling-keda/keda-scaling-trait.yaml
# To revert the component types, remove keda-scaling from allowedTraits:
#   kubectl patch clustercomponenttype service web-application worker --type=json \
#     -p '[{"op":"remove","path":"/spec/allowedTraits/<index>"}]'
#   (find the index with: kubectl get clustercomponenttype service -o jsonpath='{.spec.allowedTraits}')
# optionally:
# helm uninstall keda-add-ons-http keda -n keda
```

## Compatibility

The `keda-scaling` trait names its KEDA objects and routing after each release line, which needs OpenRiti v1.4.0 or later. For OpenRiti v1.3.x and earlier, apply `keda-scaling-trait.yaml` from commit [`a87c195`](https://github.com/openriti-platform/community-modules/blob/a87c1951d46fbe1cd8ee4837de7216f94b6342e3/autoscaling-keda/keda-scaling-trait.yaml).
