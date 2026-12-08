# CrowdSec WAF for the OpenChoreo Data Plane

This module puts the [CrowdSec](https://www.crowdsec.net/) WAF in front of your components. kgateway sends each request to an external endpoint through CrowdSec AppSec, which checks it against CrowdSec's virtual patches and OWASP CRS 4.31 and blocks attacks with a 403. You turn it on per component with the `crowdsec-waf` trait.

## Table of Contents

- [Overview](#overview)
- [Benchmark](#benchmark)
- [Installation](#installation)
- [Trait Parameters](#trait-parameters)
- [Tuning](#tuning)
- [Data sharing](#data-sharing)
- [IP bans](#ip-bans)
- [Logs and alerts](#logs-and-alerts)
- [Offline clusters](#offline-clusters)
- [Uninstall](#uninstall)
- [Compatibility](#compatibility)

## Overview

```
client --> kgateway --ext_authz--> envoy-proxy-bouncer --> CrowdSec AppSec (Coraza)
              |                          |
              v                          +--decisions--> CrowdSec LAPI
          component
```

kgateway asks the [envoy-proxy-bouncer](https://github.com/kdwils/envoy-proxy-crowdsec-bouncer) about every request on a protected route. The bouncer checks LAPI's bans and blocklist, then has AppSec inspect the request. If CrowdSec doesn't answer, the request goes through. The trait attaches the policy to each external endpoint and leaves internal ones alone.

On top of a stock CrowdSec install, the module:

- Lets CRS accept PUT, PATCH, DELETE and QUERY, and gRPC-Web, ConnectRPC and JSON variant content types.
- Adds rules for what CRS misses at level 1: XXE, SQL tautologies, encoded traversal in forms, shell commands in headers, `alert.call(...)` and out-of-band testing domains.
- Bans AI pentesting frameworks on the first hit, using the fingerprints from [ThreatDefence/agentic-attack-detections](https://github.com/ThreatDefence/agentic-attack-detections) (MIT).
- Rejects bodies over the route's limit and compressed bodies, so nothing gets past uninspected.

## Benchmark

Measured on a local bench with the same images and gateway settings:

| Suite | Result |
| --- | --- |
| [WAF Comparison Project](https://github.com/openappsec/waf-comparison-project), 73,924 attacks | 95.4% blocked |
| WAF Comparison Project, 1,040,242 legitimate requests | 80.7% allowed (about 96% without third-party retail cookies) |
| 94 API cases (JSON, GraphQL, gRPC-Web, ConnectRPC, SOAP, multipart) | 49/51 attacks blocked, 34/43 legitimate allowed |
| [CRS 4.31 regression tests](https://github.com/coreruleset/coreruleset/tree/v4.31.0/tests/regression/tests), level 1 | 2,254/2,281 blocked |
| [GoTestWAF](https://github.com/wallarm/gotestwaf), OpenAPI sample | 228/403 blocked (bypasses are Base64 or double encoded), 84/94 legitimate allowed |
| [WAF-A-MoLE](https://github.com/AvalZ/waf-a-mole), 24 SQLi seeds | 0 to 1 evaded |
| nuclei, 47 intrusive 2025 and 2026 CVEs | 34% blocked |

Limitations: binary protobuf is scanned as raw strings, responses aren't inspected, GraphQL, OData and HTML in JSON can need exclusions, and Envoy before 1.40 rejects `QUERY` over HTTP/1.1. On protobuf requests, CRS rules 942190, 942290, 942540, 932370 and 932250 are off for the whole request.

It's also worth stripping forwarding headers sent by clients at the gateway, since CRS doesn't inspect them at level 1:

```yaml
apiVersion: gateway.kgateway.dev/v1alpha1
kind: ListenerPolicy
metadata:
  name: strip-forwarding-headers
  namespace: <gateway namespace>
spec:
  targetRefs:
    - group: gateway.networking.k8s.io
      kind: Gateway
      name: <gateway name>
  default:
    httpSettings:
      earlyRequestHeaderModifier:
        remove: [x-forwarded-host, x-forwarded-server, x-forwarded-port, x-forwarded-prefix, forwarded, x-original-url, x-rewrite-url, x-original-host]
```

## Installation

You need OpenChoreo v1.3 or later with kgateway, and the `crowdsec` namespace has to reach `hub.crowdsec.net`, `hub-data.crowdsec.net` and `api.crowdsec.net`. Without egress, see [Offline clusters](#offline-clusters).

Install it on the data plane:

```bash
kubectl create namespace crowdsec
kubectl -n crowdsec create secret generic crowdsec-bouncer-key \
  --from-literal=api-key="$(openssl rand -hex 32)"
kubectl apply -f crs-plugin-configmap.yaml -f appsec-context-configmap.yaml

helm repo add crowdsec https://crowdsecurity.github.io/helm-charts
helm upgrade --install crowdsec crowdsec/crowdsec -n crowdsec --version 0.24.3 -f crowdsec-values.yaml --wait
helm upgrade --install envoy-bouncer oci://ghcr.io/kdwils/charts/envoy-proxy-bouncer -n crowdsec --version 0.8.4 -f bouncer-values.yaml --wait

kubectl apply -f gatewayextension.yaml
kubectl apply -f cluster-agent-crowdsec-rbac.yaml   # skip if the gateway-kgateway module's RBAC is applied
```

If your components already use another ext_authz policy, set `policyMerge.trafficPolicy.extAuth: DeepMerge` in the kgateway values so both apply. On kgateway 2.5 and later the WAF runs first.

Then apply the trait on the control plane:

```bash
kubectl apply -f crowdsec-waf-trait.yaml
```

Allow it in a ComponentType and add it to a component:

```yaml
# ComponentType
spec:
  allowedTraits:
    - kind: ClusterTrait
      name: crowdsec-waf
---
# Component
spec:
  traits:
    - kind: ClusterTrait
      name: crowdsec-waf
      instanceName: waf
```

To check it works, `curl https://<endpoint>/.env` should return 403. There's a full example in [samples/component-with-waf.yaml](samples/component-with-waf.yaml).

## Trait Parameters

| Parameter | Default | Description |
| --- | --- | --- |
| `enabled` | `true` | `false` removes the WAF. Needed for raw `application/octet-stream` uploads. |
| `inspectBody` | `true` | `false` checks URL and headers only. |
| `maxBodyBytes` | `65536` | Largest inspected body (1 KiB to 1 MiB). Bigger ones are rejected. |

## Tuning

If CRS blocks something legitimate, add an exclusion to `openchoreo-before.conf` in `crs-plugin-configmap.yaml`, scoped as narrowly as you can:

```
SecRule SERVER_NAME "@streq shop.example.com" \
    "id:9500100,phase:1,pass,nolog,ctl:ruleRemoveTargetById=942290;ARGS_NAMES:$filter"
```

The block's log line tells you which rule fired. Beware paranoia level 2 blocks three times as many legitimate requests.

## Data sharing

CrowdSec's community blocklist is pulled, but none of your traffic is sent (`sharing: false`, every `share_*` off). To disconnect completely, set `DISABLE_ONLINE_API` in `lapi.env`.

## IP bans

A source is banned for 4 hours after repeated CRS blocks, two different virtual patches or one agentic fingerprint. Private ranges are never banned, since many users can share one address behind a VPN or proxy. Bans need the real client IP, through `externalTrafficPolicy: Local` behind a load balancer, or trusted `X-Forwarded-For` and the bouncer's `trustedProxies` behind a proxy.

## Logs and alerts

Every block writes one line to LAPI's log, including the gateway's request ID, so you can go from a user's report to the rule that blocked them:

```json
{"event":"waf.block","host":"app.example.com","method":"GET","path":"/orders/","client":"203.0.113.7","request_id":"fc004872-...","rules":[{"id":"9500027","msg":"Nessus plugin name in User-Agent","zone":"REQUEST_HEADERS.User-Agent"}],"time":"..."}
```

If you run the Prometheus Operator, enable `appsec.metrics.podMonitor` and the bouncer's `config.prometheus.serviceMonitor`, and apply `prometheusrule-waf.yaml` with `-n <namespace>` where your rules are evaluated (the observability plane). You get alerts when the WAF fails open, a component is down or missing, the decision stream is lost or blocks jump well above the week's share.

## Offline clusters

Without egress or under Pod Security `restricted`, put the collections into an image and run it as non-root, with plain manifests instead of the chart. This module doesn't ship them. `helm template` with `crowdsec-values.yaml` is a starting point: swap in the image below and keep the AppSec acquisition and the mounts for the CRS plugin and request-ID context. The image starts `crowdsec` directly, so the chart's env settings (`COLLECTIONS`, `DISABLE_LOCAL_API`, `BOUNCER_KEY_envoy`) do nothing.

```dockerfile
FROM docker.io/crowdsecurity/crowdsec:v1.8.2
RUN mkdir -p /etc/crowdsec /var/lib/crowdsec/data \
 && cp -a /staging/etc/crowdsec/. /etc/crowdsec/ \
 && cp -a /staging/var/lib/crowdsec/data/. /var/lib/crowdsec/data/ \
 && yq -i '.cscli.hub_branch = "master"' /etc/crowdsec/config.yaml \
 && cscli hub update \
 && cscli collections install crowdsecurity/appsec-virtual-patching crowdsecurity/appsec-generic-rules crowdsecurity/crs-4.31 \
 && rm -rf /staging /etc/crowdsec/local_api_credentials.yaml \
 && chmod -R a+rX /etc/crowdsec /var/lib/crowdsec \
 && chown -R 65532:65532 /var/lib/crowdsec/data \
 && echo 'crowdsec:x:65532:65532::/tmp:/sbin/nologin' >> /etc/passwd \
 && echo 'crowdsec:x:65532:' >> /etc/group \
 && chown 65532:65532 /usr/local/lib/crowdsec/plugins/notification-file
USER 65532:65532
ENTRYPOINT ["crowdsec"]
```

Run LAPI with `-no-cs`, and give AppSec its own config with `api.server.enable: false` and machine credentials from a Secret. An init container on LAPI registers both against its database, so they survive a fresh one:

```bash
set -e
cscli machines add appsec --password "$MACHINE_PASSWORD" --force -f /dev/null
cscli bouncers delete envoy >/dev/null 2>&1 || true
cscli bouncers add envoy --key "$BOUNCER_KEY" >/dev/null
```

`MACHINE_PASSWORD` and `BOUNCER_KEY` come from Secrets, AppSec's credentials file uses the machine name `appsec`, and the output goes to `/dev/null` because `cscli bouncers add` prints the key.

For the block log, set `plugin_config` in `config.yaml.local` to `user: crowdsec` and `group: crowdsec`, in place of the chart's `root`. Rebuild the image on a schedule to pick up new virtual patches.

## Uninstall

```bash
kubectl delete -f crowdsec-waf-trait.yaml   # control plane
kubectl delete -f gatewayextension.yaml -f cluster-agent-crowdsec-rbac.yaml -f crs-plugin-configmap.yaml -f appsec-context-configmap.yaml
kubectl delete -n <namespace> -f prometheusrule-waf.yaml   # where you applied it
helm -n crowdsec uninstall envoy-bouncer crowdsec
kubectl delete namespace crowdsec
```

## Compatibility

| Component | Version | Notes |
| :-- | :-- | :-- |
| **OpenChoreo** | `>=1.3.x` | Verified on `1.3.3`. Release lines (1.4+) get their own policy |
| **kgateway** | `2.5.x` | `2.4.x` without WAF-first ordering |
| **CrowdSec** | `1.8.x` | Chart `0.24.x` |
| **envoy-proxy-bouncer** | `0.8.x` | |
