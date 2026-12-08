# Tetragon Runtime Guards for the OpenChoreo Data Plane

This module watches what runs inside your components with [Tetragon](https://tetragon.io/), an eBPF agent on every node. Six guards report, or stop, what an attacker does after getting code to run in a pod: escape the container, exploit the kernel, start a shell, read credentials, tamper with the system, call home. You turn each one on per component with a trait, and pick per environment whether it audits or enforces.

## Table of Contents

- [Overview](#overview)
- [With the CrowdSec WAF](#with-the-crowdsec-waf)
- [Guards](#guards)
- [Installation](#installation)
- [Modes](#modes)
- [Events](#events)
- [Alerts](#alerts)
- [What it cannot see](#what-it-cannot-see)
- [Node requirements](#node-requirements)
- [Cost](#cost)
- [Limitations](#limitations)
- [Uninstall](#uninstall)
- [Compatibility](#compatibility)

## Overview

```
Component (trait)            Data plane
  tetragon-exec-guard  --->   pod label tetragon.openchoreo.dev/exec-guard: audit | enforce
                                        |
                                        v
                              TracingPolicy openchoreo-exec-guard (one for all pods)
                                        |
                              Tetragon agent (DaemonSet, eBPF) --> export-stdout --> logs module
```

Each trait only adds a label to the component's pods. The module ships one TracingPolicy per guard that selects pods by that label. The kernel filters on the label first, so pods without it pay close to nothing, and the cost of a guard is the same for one component or a thousand.

Tetragon is a privileged DaemonSet that loads eBPF programs into each node's kernel. That is unlike the other modules in this repository, which run as ordinary workloads. Review it like any other node agent.

## With the CrowdSec WAF

The [security-crowdsec](../security-crowdsec) module stops known attacks at the gateway. This module watches what happens inside the pod if one gets through. They do not overlap and do not get in each other's way:

- The WAF fails open when CrowdSec is down, and no WAF blocks every new exploit. The guards do not depend on the request path, so they keep working in both cases.
- An exploit the WAF missed usually shows up next as a shell (exec guard), a token read (secrets guard) or a connection to the attacker (egress guard). In enforce mode that is where it stops.
- The guards only select labeled component pods. The CrowdSec pods, the gateway and the rest of the data plane are never matched, so enforcement cannot kill the WAF itself. CrowdSec's LAPI runs as root and calls cscli at start, which the escape and exec guards would otherwise flag.
- Nothing is added to the request path. The WAF adds latency per request at the gateway. The guards add a cgroup lookup to each hooked call on the node, see [Cost](#cost).
- Both write to the same logs module. WAF blocks carry the host and the gateway request ID, guard events carry the pod's OpenChoreo labels. Search both for the same component and time window to go from the request that got through to what it did.

## Guards

| Trait | Policy | Reports | Hooks |
| --- | --- | --- | --- |
| `tetragon-escape-guard` | `openchoreo-escape-guard` | new user namespaces, `setns`, mounts, ptrace attach, `bpf()`, module loads and autoloads, writes under `/proc/sys` and `/sys`, `su`, `sudo`, `pkexec` and `doas`, connections to container runtime, kubelet, Cilium and Tetragon sockets, file capabilities set on a file | `create_user_ns`, `sys_setns`, `security_sb_mount`, `security_move_mount`, `security_ptrace_access_check`, `security_bpf`, `security_kernel_module_request`, `sys_init_module`, `sys_finit_module`, `proc_sys_write`, `kernfs_fop_write_iter`, `security_bprm_check`, `security_socket_connect`, `security_inode_setxattr` |
| `tetragon-kernel-guard` | `openchoreo-kernel-guard` | io_uring, userfaultfd, keyrings and perf events, which kernel exploits start from and applications rarely use | `sys_io_uring_setup`, `sys_userfaultfd`, `sys_keyctl`, `sys_add_key`, `sys_request_key`, `sys_perf_event_open`, `security_file_open` |
| `tetragon-exec-guard` | `openchoreo-exec-guard` | shells, network tools (curl, wget, nc, socat and similar), tunnel and overlay clients (61 names, from frpc, chisel and cloudflared to NetBird's nblink, Tailscale, gsocket and DNS or ICMP tunnels), cryptocurrency miners, the dynamic loader run as a program, and binaries run from `/tmp`, `/var/tmp`, `/dev/shm` or a memfd | `security_bprm_check` |
| `tetragon-secrets-guard` | `openchoreo-secrets-guard` | `/var/run/secrets` (service account and workload identity tokens), `/etc/shadow`, cloud or SSH credentials under `/root` and any process's `/proc/<pid>/environ`, opened by shells, file tools (cat, cp, base64 and similar) or binaries from writable paths | `security_file_open` |
| `tetragon-egress-guard` | `openchoreo-egress-guard` | connections to anything but loopback, and listening sockets (bind shells), from shells, network tools, tunnel clients, miners or binaries from writable paths. Packet and raw sockets from any process | `security_socket_connect`, `security_socket_listen`, `security_socket_create` |
| `tetragon-tamper-guard` | `openchoreo-tamper-guard` | opens for writing, by any process, of `/etc/ld.so.preload`, accounts and sudo, PAM, cron, root's SSH keys and shell profiles | `security_file_open` |

The guards hook the kernel where it has already resolved what the call is about: the path after symlinks, the address copied into the kernel, the binary it is about to run. The exception is the unix socket path of the escape guard, see [Limitations](#limitations). A second thread cannot change the reported value after the check, and `/var/run/../run/secrets` is reported as `/run/secrets`.

The secrets and egress guards leave the application's own process alone, since reading its token or calling an API is its job. They match the tools an attacker uses instead. An attacker who does everything inside the exploited process, without starting anything, is not matched by them. The exec guard is the one that catches the usual first step, starting a shell.

### Agentic attack frameworks

Frameworks such as ARTEX, Cairn, Strix or PentAGI attack at machine speed, and the WAF module bans their fingerprints at the gateway. What they do after a successful exploit looks like any other intrusion, and the guards cover the steps published detections describe for the victim side ([ThreatDefence/agentic-attack-detections](https://github.com/ThreatDefence/agentic-attack-detections), MIT):

| After the exploit | Guard |
| --- | --- |
| A web service spawns a shell or a downloader | exec |
| A tunnel or overlay client (frp, nps, chisel, NetBird, Tailscale and similar) is dropped to pivot | exec, egress |
| A payload runs from `/tmp`, `/dev/shm` or a memfd, or through the dynamic loader | exec |
| The service account token or the environment is read | secrets |
| A reverse shell or a second stage calls home | egress |

Two signals in those detections are not visible here. Out-of-band callbacks (interactsh and similar DNS names) made by the exploited process itself need DNS names, which come from Hubble or a Cilium `toFQDNs` policy. Implant traffic patterns need a network sensor.

## Installation

You need OpenChoreo v1.3 or later and Linux 6.0 or later on the data plane nodes, see [Node requirements](#node-requirements).

Install Tetragon on the data plane. Use its own namespace, the logs modules skip `kube-system`:

```bash
helm repo add cilium https://helm.cilium.io
helm upgrade --install tetragon cilium/tetragon -n tetragon --create-namespace \
  --version 1.8.0 -f tetragon-values.yaml --wait
kubectl apply -f policies/
```

Check that every agent loaded the six guards. `STATE` must be `enabled` on every node:

```bash
for p in $(kubectl -n tetragon get pods -l app.kubernetes.io/name=tetragon -o name); do
  kubectl -n tetragon exec "$p" -c tetragon -- tetra tracingpolicy list
done
```

Then apply the traits on the control plane:

```bash
kubectl apply -f traits/
```

Allow them in a ComponentType and add them to a component:

```yaml
# ComponentType
spec:
  allowedTraits:
    - kind: ClusterTrait
      name: tetragon-exec-guard
---
# Component
spec:
  traits:
    - kind: ClusterTrait
      name: tetragon-exec-guard
      instanceName: exec
```

To make a guard mandatory for every component of a type, embed the trait in the ComponentType instead of allowing it. The trait patches Deployments, StatefulSets, Jobs and CronJobs.

To check it works, run a shell in a guarded pod and look for the event:

```bash
kubectl exec -n <namespace> <pod> -- sh -c true
kubectl -n tetragon logs ds/tetragon -c export-stdout | grep openchoreo-exec-guard
```

There's a full example in [samples/component-with-guards.yaml](samples/component-with-guards.yaml).

Tetragon's own gRPC API (CVE-2026-65960) stays out of reach of pods as long as `tetragon.grpc.address` keeps its default unix socket. The escape guard also reports guarded pods that connect to that socket.

## Modes

Each trait has one setting, `mode`, set per environment in the ReleaseBinding:

| Mode | Effect |
| --- | --- |
| `audit` (default) | The guard reports matches. |
| `enforce` | The guard reports and sends SIGKILL to the process from the kernel. |
| `off` | The guard does not apply in that environment. |

```yaml
apiVersion: openchoreo.dev/v1alpha1
kind: ReleaseBinding
spec:
  environment: production
  traitEnvironmentConfigs:
    exec:            # the trait's instanceName
      mode: enforce
```

Run a guard in audit long enough to see the component's normal behavior before you enforce it. Things that enforce mode will kill:

- `kubectl exec` with a shell, and exec probes that run `sh -c`. Use HTTP, TCP or gRPC probes.
- Entrypoint scripts that run shells after the pod starts. Start the application directly, or keep the exec guard in audit for that component.
- Applications that shell out to curl or another listed tool.
- Components that use io_uring on purpose (PostgreSQL 18 with `io_method=io_uring`, Netty's io_uring transport) or run a profiler that uses perf events, under the kernel guard.
- Images that add the running user to `/etc/passwd` at start (the arbitrary UID pattern), under the tamper guard.
- Ping with a raw socket, under the egress guard. Ping with ICMP datagram sockets is not matched.
- On Alpine and other BusyBox images, every coreutils command (`ls`, `sleep`, `cat`) is `/bin/busybox`, so the exec guard kills all of them.

A mode change edits the pod template, so the pods roll and each pod runs under one mode for its whole life. To turn off every kill of one guard on the whole cluster at once, for example during an incident, set its policy's `policy-mode` option to `monitor`. Matches are still reported.

### Injected sidecars

A guard applies to every container of a labeled pod. The NetBird client and its `resolv-conf` init container, which the NetBird operator injects through a SidecarProfile, are left out by container name: the client runs privileged, loads the WireGuard module and starts shells, and would otherwise be killed in enforce mode. To leave out another injected container, add its name to `containerSelector` in each policy. Whoever can name a container in the pod spec can also drop the guard label, so this does not widen who can turn a guard off.

### Updating a guard

Tetragon replaces a policy by unloading it and loading the new version. In between, for about one to two seconds per node in our tests, the guard is off: in a loop that started a shell every 20 ms under enforce, 151 shells ran during four updates. Changes to comments alone do not reload the policy.

Update a guard with a temporary copy, so one version is always loaded:

```bash
sed 's/^  name: openchoreo-exec-guard$/  name: openchoreo-exec-guard-next/' policies/exec-guard.yaml | kubectl apply -f -
# wait until openchoreo-exec-guard-next is enabled on every agent (tetra tracingpolicy list)
kubectl apply -f policies/exec-guard.yaml
# wait until openchoreo-exec-guard is enabled again on every agent
kubectl delete tracingpolicy openchoreo-exec-guard-next
```

With this, no shell ran during three updates in the same loop. The export filter and the alerts already include the `-next` names.

An agent restart (upgrade, eviction, crash) leaves its node without the guards until the new agent has loaded them, about five seconds in our tests. `tetragon.enableKeepSensorsOnExit` did not close that gap on 1.8.0. Restart agents one node at a time, as the DaemonSet does by default.

### When the kill lands

SIGKILL arrives when the hooked call returns. The process dies before it runs another instruction, but the call itself completes: a connect has sent its SYN, an open has opened the file. A kill at `security_bprm_check` happens before the new binary runs.

## Events

The agent writes events as JSON lines on its `export-stdout` container, so any logs module collects them like other container logs. Only events of the six guard policies are exported. Events show the process, its parent chain, the hook's arguments, the pod with its OpenChoreo labels (`openchoreo.dev/component`, `project`, `environment` and their UIDs) and, in enforce mode, the action.

```json
{"process_kprobe":{"process":{"binary":"/usr/bin/cat","arguments":"/etc/shadow","pod":{"namespace":"dp-default-default-development-f8e58905","name":"orders-development-c6d944db-6f68799fb6-ffsvw","pod_labels":{"openchoreo.dev/component":"orders","openchoreo.dev/environment":"development","openchoreo.dev/project":"default","tetragon.openchoreo.dev/secrets-guard":"audit"}}},"parent":{"binary":"/bin/runc"},"function_name":"security_file_open","args":[{"file_arg":{"path":"/etc/shadow","permission":"-rw-r-----"},"label":"file"}],"action":"KPROBE_ACTION_POST","policy_name":"openchoreo-secrets-guard"},"node_name":"k3d-openchoreo-server-0","time":"2026-12-08T21:11:20.374175621Z"}
```

This one is trimmed: real events also carry the process IDs, capabilities, namespaces, the full label set and the parent chain.

The logs module attributes these lines to the Tetragon pod, not to the component. Search by `pod_labels` inside the event to find a component's events.

The first process of a `kubectl exec` is reported as `runc` with no pod, because it has not joined the pod yet when it starts. Its events and kills show the node but not the component.

`tetragon-values.yaml` also caps export at 6000 events per minute per node, masks password and token flags in process arguments, and adds capabilities and namespaces to each event.

## Alerts

If you run the Prometheus Operator, set `tetragon.prometheus.serviceMonitor.enabled=true` and apply `prometheusrule-tetragon.yaml` with `-n <namespace>` where your rules are evaluated (the observability plane). You get an alert when:

- a guard matches, with the namespace, pod and binary,
- a policy fails to load on a node, or fewer than six guards are enabled there,
- an agent is down or a node has none,
- events are lost between the kernel and the agent, or dropped by the export rate limit.

A guard that did not load is silent: its pods look clean. A hook can be missing on a kernel, or renamed in a new one, so treat a load failure like the guard being off on that node.

## What it cannot see

Tetragon on the node sees processes that share the node's kernel.

| Runtime | What the guards see |
| --- | --- |
| runc (default) | Everything listed above, and enforce works. |
| Kata Containers | Nothing inside the pod. The pod runs its own kernel in a VM, the node sees only the hypervisor and virtiofsd. A Tetragon sidecar inside the VM did not report either. |
| gVisor | The gVisor Sentry, not the application. Use gVisor's own runtime monitoring. |

A guarded component on Kata or gVisor reports nothing, which looks the same as a clean one. Do not count those components as covered.

## Node requirements

- Linux 6.0 or later with BTF (`/sys/kernel/btf/vmlinux`), which current AKS, EKS and GKE node images have.
- Every hooked function must exist on the node's kernel. A missing one fails the whole policy on that node, which `TetragonPolicyNotLoaded` reports. `proc_sys_write` and `kernfs_fop_write_iter` are internal functions and the likeliest to change between kernels.
- The SIGKILL action works on any of these kernels. It needs neither BPF LSM nor `CONFIG_BPF_KPROBE_OVERRIDE`.

Check a node's kernel before you rely on a guard there:

```bash
kubectl debug node/<node> -it --image=busybox -- sh -c \
  'uname -r; ls /sys/kernel/btf/vmlinux; for f in create_user_ns proc_sys_write kernfs_fop_write_iter security_bprm_check security_file_open security_socket_connect; do grep -qw "$f" /host/proc/kallsyms && echo "$f ok" || echo "$f MISSING"; done'
```

## Cost

Every hooked call on a node runs the guard's eBPF program, guarded pod or not. For a pod without a guard label it stops after a cgroup lookup. The guards hook calls that are rare in a web service (exec, open of a file, connect, namespace and mount calls), not reads and writes. Tetragon's `tetragon_overhead_program_seconds_total` and `tetragon_overhead_program_runs_total` metrics give the measured time per hook on each node.

One shared policy per guard is a deliberate choice. A policy per component would load another copy of each program for every component, and every call on the node would run all of them.

## Limitations

- The tool lists match on the binary's path suffix, so a renamed copy (`/app/x` copied from `/bin/sh`) is not matched by the tool lists. The exec guard still catches it when it runs from `/tmp`, `/var/tmp`, `/dev/shm` or a memfd.
- Interpreters (python, node, perl, ruby, php) are not in the lists, since they are often the application itself. A `python -c` started from a shell is caught at the shell, but an interpreter reading its own environment or opening a connection is not.
- Credentials under other users' home directories and secrets mounted at custom paths are not in the secrets guard's list. Add prefixes to `policies/secrets-guard.yaml` (up to 8).
- Tunnel clients are matched by name, from the projects in [awesome-tunneling](https://github.com/anderspitman/awesome-tunneling) plus DNS and ICMP tunnels. Names too generic to match on are left out (ligolo-ng's `agent` and `proxy`, n2n's `edge`, localtunnel's `lt`), as are tunnels that run as a script under an interpreter. A renamed copy outside the writable paths is not matched either.
- The egress guard covers `connect()` and `listen()`. UDP sent with `sendto` on an unconnected socket is not covered.
- Runtime sockets are matched on the path the caller passed to `connect()`, which the kernel has not resolved: a relative path, a symlink or a socket mounted at another path is not matched. Forbid hostPath mounts of these sockets at admission, for example with the security-kubewarden module or Pod Security `restricted`.
- Setting a file capability is reported twice on overlayfs, once for the overlay file and once for the layer below.
- Policies apply once Tetragon has mapped the container to its pod through the Kubernetes API. What a container runs before that is not matched.
- Pod labels can be changed by anyone allowed to patch pods in the namespace, which would take a pod out of a guard. Keep that permission away from workloads.
- On kind and k3d, where nodes are containers, runc does not run in the namespaces Tetragon takes for the host's. The escape guard then also reports the `setns` calls of every `kubectl exec`, and in enforce mode kills them, which breaks `kubectl exec` into those pods. On a regular node runc joins the pod from the host mount namespace and is left out.

## Uninstall

```bash
kubectl delete -f traits/   # control plane, after removing the traits from components
kubectl delete -f policies/
helm -n tetragon uninstall tetragon
kubectl delete namespace tetragon
kubectl delete -n <namespace> -f prometheusrule-tetragon.yaml   # where you applied it
```

## Compatibility

| Component | Version | Notes |
| :-- | :-- | :-- |
| **OpenChoreo** | `>=1.3.x` | Verified on `1.3.4` |
| **Tetragon** | `1.8.x` | `matchWorkloads` selectors and the `policy-mode` option. Verified on `1.8.0` |
| **Linux** | `>=6.0` | BTF required. Hooks verified on `7.3` |
