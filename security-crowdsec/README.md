# CrowdSec WAF for the OpenChoreo Data Plane

This module puts the [CrowdSec](https://www.crowdsec.net/) WAF in front of OpenChoreo components exposed through kgateway. Requests to a component's external endpoints are checked at the gateway against CrowdSec's virtual patches (CVE-specific rules) and the OWASP Core Rule Set (CRS) 4.31, and known attacks get a 403 before they reach the application.

It is configured declaratively with the `crowdsec-waf` ClusterTrait. The module publishes no image or chart of its own: it uses the upstream CrowdSec chart, the upstream bouncer chart, and a few manifests.

## Table of Contents

- [Overview](#overview)
- [What it protects and what it doesn't](#what-it-protects-and-what-it-doesnt)
- [Installation](#installation)
- [Trait Parameters](#trait-parameters)
- [Tuning](#tuning)
- [Data sharing](#data-sharing)
- [IP bans](#ip-bans)
- [Block log and alerts](#block-log-and-alerts)
- [Offline and Pod Security restricted clusters](#offline-and-pod-security-restricted-clusters)
- [Uninstall](#uninstall)
- [Compatibility](#compatibility)

## Overview

```
client ──▶ kgateway (Envoy) ──ext_authz (gRPC)──▶ envoy-proxy-bouncer ──HTTP──▶ CrowdSec AppSec
              │                                         │                         (Coraza: virtual
              │                                         └──decision stream──▶      patches + CRS)
              ▼                                                        CrowdSec LAPI
          component                                                    (alerts, decisions,
                                                                        blocklists)
```

- **CrowdSec LAPI** stores alerts and decisions and, unless disabled, pulls CrowdSec's community blocklist.
- **CrowdSec AppSec** is the WAF engine (Coraza). It runs `crowdsecurity/appsec-default` (virtual patches and generic rules) and `openchoreo/waf` (CRS 4.31 in band, blocking).
- **[envoy-proxy-bouncer](https://github.com/kdwils/envoy-proxy-crowdsec-bouncer)** is the ext_authz service kgateway calls. It enforces LAPI decisions (IP bans, blocklists) from memory and asks AppSec about each request.
- **`crowdsec-waf` GatewayExtension** points kgateway at the bouncer. Both fail open: a WAF outage lets traffic through instead of taking down every protected route.
- **`crowdsec-waf` ClusterTrait** renders one kgateway `TrafficPolicy` per external HTTP, GraphQL or Websocket endpoint of a component.

### Key Design Decisions

- **External endpoints only.** The trait covers endpoints with `external` visibility. Internal endpoints are left alone: regex rules misfire, and the noise rarely pays off where only internal callers can reach the route.
- **XML external entities are blocked** by a small extra rule (`openchoreo/xxe`): CRS at paranoia level 1 misses them in XML bodies.
- **AI pentesting frameworks are blocked by fingerprint.** ARTEX, HexStrike, CyberStrikeAI and the tools AI pentesting agents drive leave user agents, probe markers, requests for AI assistant credential and MCP files and unsigned `alg:none` JWTs. The `openchoreo/agentic-*` rules, converted from [ThreatDefence/agentic-attack-detections](https://github.com/ThreatDefence/agentic-attack-detections) (MIT), block them, and one hit bans the source (`openchoreo/agentic-framework`). AI agents people also use for real work (Claude Code, Qwen Code and others) are only recorded.
- **Bodies the WAF can't read are rejected.** Envoy sends the WAF at most the route's `maxBodyBytes` of the body. A payload placed after that limit would never be inspected, so bigger bodies are rejected in two ways, and both are needed. With `allowPartialMessage: false`, Envoy answers 413 while a body is still arriving past the limit. A body Envoy already holds in full reaches the WAF cut at the limit and marked `x-envoy-auth-partial-body: true`, and the WAF drops it (403). Envoy 1.39 marks a body cut at exactly the limit as complete, so the header alone, with partial messages allowed, lets about 1 in 4 oversized bodies through. Compressed request bodies are dropped too (the engine doesn't decompress them). Routes that take bigger bodies opt in per component.
- **CRS defaults adjusted for APIs.** CRS only allows GET, HEAD, POST and OPTIONS and a short list of content types. The bundled CRS plugin adds PUT, PATCH, DELETE and QUERY, and the gRPC-Web, ConnectRPC, report and JSON variant content types. It also stops CRS 920180 from scoring every empty POST (Envoy enforces HTTP framing), runs the SQL tautology rule 942130 at paranoia level 1, and checks raw form bodies for encoded path traversal, which CRS misses once the form parser has decoded them. Six more rules close level 1 gaps GoTestWAF finds: shell commands in headers other than `User-Agent` and `Referer`, JavaScript called through `.call` or `.apply` (`alert.call(null,1)`), backtick commands in option values (``--exec=`id` ``), out-of-band testing domains (Burp Collaborator, interactsh), Nessus plugin names and response splitting through Unicode line breaks.
- **Every block is logged, an outage alerts.** LAPI writes one `waf.block` JSON line per block (rules, host, path, the gateway's request ID) for any logs backend, and `prometheusrule-waf.yaml` alerts when the WAF fails open, a component is down or blocks jump (see [Block log and alerts](#block-log-and-alerts)).

## What it protects and what it doesn't

Measured on a local bench with the same images, Envoy ext_authz settings and this module's rules and tuning:

| Test | Result |
| --- | --- |
| [WAF Comparison Project](https://github.com/openappsec/waf-comparison-project) attack payloads (all 73,924) | 95.4% blocked (Log4Shell, Shellshock, XXE 100%, XSS 99.97%, command injection 96.4%, SQLi 91.3%, path traversal 88.7%) |
| WAF Comparison Project legitimate requests (all 1,040,242, from 185 retail and media sites) | 80.7% allowed. Most blocks come from third-party cookies these sites carry (Akamai `_abck`, Mixpanel, Riskified) and analytics beacons, about 96% allowed without those (estimated from a replayed sample of the blocks). The 0.3% with bodies over 64 KiB get 413, which the project counts as allowed |
| 94 hand-made cases: JSON, GraphQL, ConnectRPC, gRPC-Web, SOAP, multipart, headers, cookies, encodings, oversized bodies, OIDC sign-in callbacks, logout, browser telemetry | 49 of 51 attacks stopped, 34 of 43 legitimate requests allowed (the misses are listed in the bench report: binary uploads, which need `waf.enabled: false`, GraphQL, OData, HTML and code in JSON) |
| [CRS 4.31 regression tests](https://github.com/coreruleset/coreruleset/tree/v4.31.0/tests/regression/tests) for paranoia level 1 rules, run with go-ftw and judged by status code | 2,254 of 2,281 attack tests blocked. The 27 others: Envoy rejects the request first (invalid methods, a `Referer` that isn't a valid URL is removed before any filter), the methods and content types the plugin allows, argument limit rules that only run with limits set, and 922130 (non-ASCII multipart header names), which never fires. 563 of 651 legitimate tests pass, the failures are other rules blocking the same request |
| [GoTestWAF](https://github.com/wallarm/gotestwaf) payloads placed into a sample orders API (OpenAPI: path, query and header parameters, JSON, XML and form bodies) | 228 of 403 attacks blocked, 84 of 94 legitimate requests allowed. 172 of the 175 bypasses are Base64 or double URL encoded, which only matter to an app that decodes the field itself. The other 3 put the payload in `X-Request-Id`, which Envoy replaces before the WAF and the app see it |
| [WAF-A-MoLE](https://github.com/AvalZ/waf-a-mole) SQL injection mutations, 12 seeds in a query parameter and a JSON field, 800 tries each | 0 to 1 of 24 evaded |
| ThreatDefence's test requests for its agentic framework signatures (13 framework requests, 22 near misses) | 13 of 13 blocked, 19 of 22 near misses allowed (the 3 others are dot-folder paths CRS 930120 blocks on its own) |
| nuclei templates for 2025 and 2026 CVEs, intrusive and fully sent (47) | 34.0% blocked, 29.5% for the 44 without a CrowdSec virtual patch (a 0-day proxy) |

Known gaps:

- **Binary protobuf** (gRPC-Web, `application/proto`) is scanned as raw strings, without field structure. Validate the schema in the application (for example protovalidate). ConnectRPC over JSON is fully inspected.
- **Application-specific false positives**: GraphQL queries, OData `$filter`, HTML bodies and code snippets can trigger CRS. Add exclusions (see [Tuning](#tuning)).
- **Headers CRS doesn't inspect at paranoia level 1**, such as `X-Forwarded-Host`. Strip client-sent forwarding and URL-override headers at the gateway instead (see [Recommended gateway settings](#recommended-gateway-settings)).
- **Responses** are not inspected (ext_authz only sees requests).
- **The HTTP `QUERY` method** (RFC 10008) is allowed by the CRS plugin, but Envoy before 1.40 rejects it over HTTP/1.1. HTTP/2 works.
- **New CVEs**: virtual patches arrive with the CrowdSec hub. With the stock image they refresh when the AppSec pods restart.

## Recommended gateway settings

When nothing in front of the gateway is an L7 proxy, any `X-Forwarded-Host`, `Forwarded`, `X-Original-URL` or similar header comes from the client. Apps build redirect and reset links from the first two, and IIS, Symfony and Laminas take the path from the others after the gateway's path rules ran. CRS doesn't inspect them at paranoia level 1. Remove them before the WAF and routing with a kgateway `ListenerPolicy` attached to each gateway. `X-Forwarded-For` and `X-Forwarded-Proto` stay, Envoy rewrites them itself:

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

Skip this if a proxy in front of the gateway sets these headers for the apps.

## Installation

### Prerequisites

- An OpenChoreo v1.3.x+ control plane and data plane (see [Compatibility](#compatibility)). The data-plane gateway needs to be kgateway, which is the OpenChoreo default.
- kubectl and Helm with access to the data plane cluster
- Pods in the `crowdsec` namespace can reach `hub.crowdsec.net` and `hub-data.crowdsec.net` at start (collections are installed then), and `api.crowdsec.net` unless the Central API is disabled. For clusters without egress see [Offline and Pod Security restricted clusters](#offline-and-pod-security-restricted-clusters).

### Step 1: Create the namespace and the bouncer key

```bash
kubectl create namespace crowdsec
kubectl -n crowdsec create secret generic crowdsec-bouncer-key \
  --from-literal=api-key="$(openssl rand -hex 32)"
```

LAPI registers the bouncer with this key at start, and the bouncer uses it for LAPI and AppSec.

### Step 2: Install CrowdSec (LAPI and AppSec)

```bash
kubectl apply -f crs-plugin-configmap.yaml -f appsec-context-configmap.yaml

helm repo add crowdsec https://crowdsecurity.github.io/helm-charts
helm repo update crowdsec

helm upgrade --install crowdsec crowdsec/crowdsec \
  --namespace crowdsec \
  --version 0.24.3 \
  -f crowdsec-values.yaml \
  --wait
```

### Step 3: Install the bouncer

```bash
helm upgrade --install envoy-bouncer oci://ghcr.io/kdwils/charts/envoy-proxy-bouncer \
  --namespace crowdsec \
  --version 0.8.4 \
  -f bouncer-values.yaml \
  --wait
```

### Step 4: Create the GatewayExtension

```bash
kubectl apply -f gatewayextension.yaml
```

### Step 5: Grant RBAC permissions

The data plane cluster agent applies the TrafficPolicies the trait renders. Skip this step if the [gateway-kgateway](../gateway-kgateway/) module's RBAC is already applied.

```bash
kubectl apply -f cluster-agent-crowdsec-rbac.yaml
```

### Step 6: Combine with other ext_authz policies (optional)

kgateway merges two `TrafficPolicy` objects that set `extAuth` on the same route shallowly by default, so only one of them applies. If components also use another ext_authz policy (e.g. a external captcha, a custom authorizer), set this in the kgateway Helm values:

```yaml
policyMerge:
  trafficPolicy:
    extAuth: DeepMerge
```

The GatewayExtension's `kgateway.dev/policy-weight` annotation runs the WAF before the others (kgateway 2.5 and later).

### Step 7: Apply the ClusterTrait

On the control plane:

```bash
kubectl apply -f crowdsec-waf-trait.yaml
```

### Step 8: Add to ComponentType

Add `crowdsec-waf` to the `allowedTraits` of the target ComponentType, or embed it in `traits` to protect every component of that type:

```yaml
spec:
  allowedTraits:
    - kind: ClusterTrait
      name: crowdsec-waf
```

### Step 9: Use it in a Component

```yaml
spec:
  traits:
    - kind: ClusterTrait
      name: crowdsec-waf
      instanceName: waf
```

See [samples/component-with-waf.yaml](samples/component-with-waf.yaml).

### Verify

```bash
curl -s -o /dev/null -w '%{http_code}\n' "https://<endpoint-url>/"            # the app's usual answer
curl -s -o /dev/null -w '%{http_code}\n' "https://<endpoint-url>/.env"        # 403
curl -s -o /dev/null -w '%{http_code}\n' "https://<endpoint-url>/?q=<script>alert(1)</script>"   # 403
kubectl -n crowdsec exec deploy/crowdsec-lapi -- cscli alerts list
```

## Trait Parameters

| Parameter | Type | Default | Description |
| --- | --- | --- | --- |
| `enabled` | boolean | `true` | `false` removes the WAF from the component's endpoints. |
| `inspectBody` | boolean | `true` | Send the request body to the WAF. `false` keeps the URL and header checks only, for streaming requests or uploads too big for `maxBodyBytes`. |
| `maxBodyBytes` | integer | `65536` | Largest body the WAF inspects (1 KiB to 1 MiB). Bigger bodies are rejected while `inspectBody` is `true`. |

Raw `application/octet-stream` bodies are rejected by CRS (920420), components that take them need `enabled: false`.

## Tuning

CRS configuration lives in the CRS plugin (`crs-plugin-configmap.yaml`), mounted at `/var/lib/crowdsec/data/crs-plugins/openchoreo/`. Add exclusions to `openchoreo-before.conf`, scoped as narrowly as possible, for example one rule on one parameter of one host:

```
SecRule SERVER_NAME "@streq shop.example.com" \
    "id:9500100,phase:1,pass,nolog,ctl:ruleRemoveTargetById=942290;ARGS_NAMES:$filter"
```

Find the rule behind a false positive with `cscli alerts inspect -d <id>` on LAPI. The CrowdSec hub also ships the CRS team's exclusion plugins for common applications (`crowdsecurity/crs-exclusion-plugin-*`). See [CRS customization](https://docs.crowdsec.net/docs/appsec/crs/customization/).

Paranoia level 2 catches more (SQLi 98.5%, path traversal 92.1% in the bench) but blocks about three times as many legitimate requests (61% of a WCP sample, against 21% at level 1), including ConnectRPC, gRPC-Web, rich text and URLs in JSON. Stay on level 1 unless the application is tuned for it. The plugin already takes the level 2 tautology rule, the one that closes most SQL injection mutations.

## Data sharing

LAPI registers with CrowdSec's Central API (CAPI) and pulls the community blocklist. The values file sets:

- `sharing: false`: no signals are sent about your traffic. Only the CAPI login (with the installed scenario list) and component names and versions every 30 minutes leave the cluster.
- `share_context: false`, `share_custom: false`, `share_tainted: false`, `share_manual_decisions: false`: even with sharing on, no request details (URL, headers, user agent), custom scenarios or manual decisions are sent.
- `disable_usage_metrics_export: true`.

With `sharing: true`, each alert from an unmodified hub scenario sends the scenario name and version, the source IP with its AS and country, timestamps and the machine ID. Source IPs are personal data under the GDPR. Engines that contribute signals regularly get the full community blocklist, non-contributors may get a smaller one. To cut CAPI off entirely, set `DISABLE_ONLINE_API` in `lapi.env`.

## IP bans

Scenarios turn WAF hits into IP bans, which the bouncer enforces: `crowdsecurity/appsec-native` after 4 CRS blocks within about 30 seconds, `crowdsecurity/appsec-vpatch` after two different virtual patches, `openchoreo/agentic-framework` after one agentic framework fingerprint. That stops the block-and-retry loop automated and AI-driven scanners rely on. The values file bans public IPs for 4 hours and never bans private, CGNAT or loopback ranges (`profiles.yaml`): traffic from a VPN, mesh or proxy hop often shares one address, and a ban would lock out everyone behind it. Alerts are still recorded for those ranges.

Bans need the real client IP at the gateway. CrowdSec drops events from private addresses before its scenarios run, so if every request reaches the gateway from a load balancer or proxy address, nothing is ever banned. Behind a load balancer use `externalTrafficPolicy: Local`, behind a proxy make Envoy trust its `X-Forwarded-For` and set the bouncer's `trustedProxies`.

## Block log and alerts

A blocked request should never leave the team guessing. LAPI writes one JSON line per WAF block to its stdout, so any logs pipeline that collects container logs picks it up (OpenObserve, OpenSearch, Loki):

```json
{"event":"waf.block","time":"2026-12-07T14:36:33Z","host":"app.example.com","method":"GET","path":"/orders/","client":"203.0.113.7","request_id":"fc004872-dad1-950e-aa60-c61b31a4fc97","rules":[{"id":"9500027","msg":"Nessus plugin name in User-Agent","zone":"REQUEST_HEADERS.User-Agent"}]}
```

`request_id` is the gateway's `X-Request-Id`, the same ID as in Envoy's access log and in the response when the listener returns it, so a user's report leads to the rule that blocked them. The path drops its query string and the matched data is never written: both can hold secrets. It comes from the `waf_events` file notification and the first profile in `crowdsec-values.yaml`, and the request ID from `appsec-context-configmap.yaml`.

The WAF fails open, so an outage is silent unless something watches it. With the Prometheus Operator CRDs on the data plane, set `appsec.metrics.podMonitor.enabled` in `crowdsec-values.yaml` and `config.prometheus.serviceMonitor.enabled` in `bouncer-values.yaml`, then apply `prometheusrule-waf.yaml` where Prometheus evaluates rules (OpenChoreo's metrics module: the observability plane):

| Alert | Fires when |
| --- | --- |
| `WafFailingOpen` (critical) | The bouncer couldn't get a verdict from AppSec and let requests through uninspected |
| `WafComponentDown` (critical) | The bouncer or an AppSec pod is down |
| `WafDecisionStreamDown` | The bouncer lost the LAPI decision stream: requests are inspected, new bans don't arrive |
| `WafBlockingMore` | Over 20% of inspected requests are blocked (at least 100 in 30 minutes) |

False positives need a log query, so they belong to the logs backend. A good signal is a rule blocking a host and path several times while the same path keeps answering 2xx in the gateway's access log: the WAF is breaking an endpoint that works. Counting distinct clients doesn't work, bot waves spray one signature from many addresses, but their paths 404.

## Offline and Pod Security restricted clusters

The stock CrowdSec image installs hub collections at start, runs as root and writes to its own filesystem. For clusters without egress, or with the Pod Security `restricted` profile, put the collections into a derived image and run `crowdsec` directly as a non-root user with a read-only root filesystem:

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
 && echo 'crowdsec:x:65532:65532::/tmp:/sbin/nologin' >> /etc/passwd \
 && echo 'crowdsec:x:65532:' >> /etc/group \
 && chown 65532:65532 /usr/local/lib/crowdsec/plugins/notification-file
USER 65532:65532
ENTRYPOINT ["crowdsec"]
```

The last three lines are for the block log: CrowdSec looks its plugin user up by name and only runs plugins owned by it, so set `plugin_config` to `crowdsec` in this variant. This freezes the hub content: new virtual patches only arrive when it is rebuilt, so it's recommended to rebuild it on a schedule. The chart's startup scripts expect the stock entrypoint, so this variant needs plain manifests instead of the chart.

## Uninstall

```bash
kubectl delete -f crowdsec-waf-trait.yaml          # control plane, after removing the trait from components
kubectl delete -f gatewayextension.yaml -f cluster-agent-crowdsec-rbac.yaml -f crs-plugin-configmap.yaml -f appsec-context-configmap.yaml
kubectl delete -f prometheusrule-waf.yaml            # where you applied it
helm -n crowdsec uninstall envoy-bouncer crowdsec
kubectl delete namespace crowdsec
```

## Compatibility

This module integrates CrowdSec, the envoy-proxy-bouncer and kgateway with OpenChoreo, and is compatible with the following versions.

| Component               | Compatible Version | Notes                                                                 |
| :---------------------- | :----------------- | :-------------------------------------------------------------------- |
| **OpenChoreo**          | `>=1.3.x`          | Verified on `1.3.3`                                                   |
| **kgateway**            | `2.5.x`            | `2.4.x` works without the filter order set by the policy weight       |
| **CrowdSec**            | `1.8.x`            | Chart `0.24.x`, `crowdsecurity/crs-4.31` collection                   |
| **envoy-proxy-bouncer** | `0.8.x`            |                                                                       |

The `crowdsec-waf` trait attaches its TrafficPolicy to each release line's own HTTPRoute on OpenChoreo v1.4.0 and later, and to the component's HTTPRoute on v1.3.x, where release lines don't exist.
