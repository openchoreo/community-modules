# Tetragon Runtime Guards for the OpenChoreo Data Plane

This module watches what runs inside your components with [Tetragon](https://tetragon.io/), an eBPF agent on every node. Six guards report, or stop, what an attacker does after getting code to run in a pod: escape the container, exploit the kernel, start a shell, read credentials, tamper with the system, call home. You turn each one on per component with a trait, and pick per environment whether it audits or enforces.

## Table of Contents

- [Overview](#overview)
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

## Guards

| Trait | Policy | Reports | Hooks |
| --- | --- | --- | --- |
| `tetragon-escape-guard` | `openchoreo-escape-guard` | new user namespaces, `setns`, mounts, ptrace attach, `bpf()`, module loads and autoloads, writes under `/proc/sys` and `/sys`, `su`, `sudo`, `pkexec` and `doas`, connections to container runtime, kubelet, CNI and node agent sockets, file capabilities set on a file | `create_user_ns`, `sys_setns`, `security_sb_mount`, `security_move_mount`, `security_ptrace_access_check`, `security_bpf`, `security_kernel_module_request`, `sys_init_module`, `sys_finit_module`, `proc_sys_write`, `kernfs_fop_write_iter`, `security_bprm_check`, `security_socket_connect`, `security_inode_setxattr` |
| `tetragon-kernel-guard` | `openchoreo-kernel-guard` | io_uring, userfaultfd, keyrings and perf events, which kernel exploits start from and applications rarely use | `sys_io_uring_setup`, `sys_userfaultfd`, `sys_keyctl`, `sys_add_key`, `sys_request_key`, `sys_perf_event_open`, `security_file_open` |
| `tetragon-exec-guard` | `openchoreo-exec-guard` | shells, network tools (curl, wget, nc, socat and similar), tunnel and overlay clients (61 names, from frpc, chisel and cloudflared to userspace VPN clients, gsocket and DNS or ICMP tunnels), cryptocurrency miners, the dynamic loader run as a program, binaries run from `/tmp`, `/var/tmp`, `/dev/shm` or a memfd, the same files mapped executable without exec (in-memory loaders, also through the `READ_IMPLIES_EXEC` personality), writes to `/proc/<pid>/mem` and, in [strict mode](#strict-mode), any program a process in the container starts | `security_bprm_check`, `security_mmap_file`, `security_file_mprotect`, `sys_personality`, `security_file_open` |
| `tetragon-secrets-guard` | `openchoreo-secrets-guard` | `/var/run/secrets` (service account and workload identity tokens), `/etc/shadow`, cloud or SSH credentials under `/root` and any process's `/proc/<pid>/environ`, opened by shells, file tools (cat, cp, base64 and similar) or binaries from writable paths | `security_file_open` |
| `tetragon-egress-guard` | `openchoreo-egress-guard` | connections to anything but loopback, and listening sockets (bind shells), from shells, network tools, tunnel clients, miners or binaries from writable paths. Packet, raw and ICMP datagram sockets from any process | `security_socket_connect`, `security_socket_listen`, `security_socket_create`, `ping_init_sock` |
| `tetragon-tamper-guard` | `openchoreo-tamper-guard` | opens for writing, by any process, of `/etc/ld.so.preload`, accounts and sudo, PAM, cron, SSH authorized keys and shell profiles, and renames, hard links and symlinks that put a file there | `security_file_open`, `security_inode_rename`, `security_inode_link`, `security_inode_symlink` |

The guards hook the kernel where it has already resolved what the call is about: the path after symlinks, the address copied into the kernel, the binary it is about to run. The exception is the unix socket path of the escape guard, see [Limitations](#limitations). A second thread cannot change the reported value after the check, and `/var/run/../run/secrets` is reported as `/run/secrets`.

The secrets and egress guards leave the application's own process alone, since reading its token or calling an API is its job. They match the tools an attacker uses instead. Packet, raw and ICMP datagram sockets are the exception: the egress guard reports them for any process, the application included. An attacker who does everything inside the exploited process, without starting anything, is not matched by them. The exec guard is the one that catches the usual first step, starting a shell.

### Agentic attack frameworks

Frameworks such as ARTEX, Cairn, Strix or PentAGI attack at machine speed. What they do after a successful exploit looks like any other intrusion, and the guards cover the steps published detections describe for the victim side ([ThreatDefence/agentic-attack-detections](https://github.com/ThreatDefence/agentic-attack-detections), MIT):

| After the exploit | Guard |
| --- | --- |
| A web service spawns a shell or a downloader | exec |
| A tunnel or overlay client (frp, nps, chisel and similar) is dropped to pivot | exec, egress |
| A payload runs from `/tmp`, `/dev/shm` or a memfd, through the dynamic loader, or is loaded into memory without exec | exec |
| The service account token or the environment is read | secrets |
| A reverse shell or a second stage calls home | egress |

Two signals in those detections are not visible here. Out-of-band callbacks (interactsh and similar DNS names) made by the exploited process itself need DNS names, which come from a DNS-aware network policy or flow sensor. Implant traffic patterns need a network sensor.

## Installation

You need OpenChoreo v1.3 or later and Linux 6.0 or later on the data plane nodes, see [Node requirements](#node-requirements).

Install Tetragon on the data plane. Use its own namespace, the logs modules skip `kube-system`. If Pod Security admission is enforced on the cluster, create the namespace first and label it, since the agent needs host access:

```bash
kubectl create namespace tetragon
kubectl label namespace tetragon pod-security.kubernetes.io/enforce=privileged
```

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
kubectl -n tetragon logs -l app.kubernetes.io/name=tetragon -c export-stdout --tail=-1 --max-log-requests=50 | grep openchoreo-exec-guard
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
- Components that use io_uring on purpose (some databases and network runtimes) or run a profiler that uses perf events, under the kernel guard.
- Images that add the running user to `/etc/passwd` at start (the arbitrary UID pattern), under the tamper guard.
- Ping, with a raw or an ICMP datagram socket, under the egress guard.
- Native libraries unpacked to `/tmp` and loaded from there, as some JVM libraries do (Netty, snappy-java, sqlite-jdbc), under the exec guard. Point their temporary directory at another path.
- On Alpine and other BusyBox images, every coreutils command (`ls`, `sleep`, `cat`) is `/bin/busybox`, so the exec guard kills all of them.

A mode change edits the pod template, so the pods roll and each pod runs under one mode for its whole life. A Job's pod template can't change: delete the Job to change its mode. To turn off every kill of one guard on the whole cluster at once, for example during an incident, set its policy's `policy-mode` option to `monitor`, and the `-next` copy's too if an update is under way. Matches are still reported.

### Strict mode

The exec guard's lists match programs by name, which can never cover every renamed copy or every distribution's name for a tool. For a component that starts no other programs, which is most compiled services, set the trait's `strict` parameter instead:

```yaml
traits:
  - kind: ClusterTrait
    name: tetragon-exec-guard
    instanceName: exec
    parameters:
      strict: true
```

In strict mode the guard also matches any program that a process in the container starts, whatever it is called. Only the container runtime may start one: the entrypoint, `kubectl exec` and exec probes. So the first program an attacker runs is matched, whether it is a shell, a renamed copy or a dropped binary. It follows the trait's mode, audit or enforce, per environment.

The runtime is recognized by the name of the OCI runtime binary that starts the process: `runc`, `crun`, `youki` or `sysbox-runc`. CRI-O, containerd, Docker and Podman all start containers through one of these. A program with one of these names that the image itself ships is trusted like the runtime. Copying or renaming a file to such a name does not help an attacker, since running it is already a match. Add another runtime to the strict entries of `policies/exec-guard.yaml`. A runtime that is missing there shows up in audit as a match on every probe and `kubectl exec`. Strict mode has been run with runc, crun and youki under containerd.

Strict mode kills, in enforce, entrypoint scripts that start the application, applications that start helper programs (Node.js `child_process`, Python's `forkserver` and `spawn`, CGI) and commands run from a `kubectl exec` shell. It applies to every container of the pod, so a sidecar that starts programs (a service mesh agent starting its proxy) needs a `containerSelector`, see [Injected sidecars](#injected-sidecars). Run it in audit first.

### Injected sidecars

A guard applies to every container of a labeled pod. If an injected sidecar needs what a guard matches, for example a VPN client that runs privileged and loads kernel modules, leave it out by container name with a `containerSelector` in each policy:

```yaml
spec:
  containerSelector:
    matchExpressions:
      - key: name
        operator: NotIn
        values: [<sidecar container name>]
```

Whoever can name a container in the pod spec can also drop the guard label, so this does not widen who can turn a guard off.

### Updating a guard

Tetragon replaces a policy by unloading it and loading the new version. In between, for a second or two on each node, the guard is off. Changes to comments alone do not reload the policy.

Update a guard with a temporary copy, so one version is always loaded:

```bash
sed 's/^  name: openchoreo-exec-guard$/  name: openchoreo-exec-guard-next/' policies/exec-guard.yaml | kubectl apply -f -
# wait until openchoreo-exec-guard-next is enabled on every agent (tetra tracingpolicy list)
kubectl apply -f policies/exec-guard.yaml
# wait until openchoreo-exec-guard is enabled again on every agent
kubectl delete tracingpolicy openchoreo-exec-guard-next
```

The export filter and the alerts already include the `-next` names.

An agent restart (upgrade, eviction, crash) leaves its node without the guards for a few seconds, until the new agent has loaded them. `tetragon.enableKeepSensorsOnExit` does not close that gap on 1.8.0. Restart agents one node at a time, as the DaemonSet does by default.

### When the kill lands

SIGKILL arrives when the hooked call returns. The process dies before it runs another instruction, but the call itself completes: a connect has sent its SYN, an open has opened the file. A kill at `security_bprm_check` happens before the new binary runs.

## Events

The agent writes events as JSON lines on its `export-stdout` container, so any logs module collects them like other container logs. Only events of the six guard policies are exported. Events show the process, its parent chain, the hook's arguments, the pod with its OpenChoreo labels (`openchoreo.dev/component`, `project`, `environment` and their UIDs) and, in enforce mode, the action.

```json
{"process_kprobe":{"process":{"binary":"/usr/bin/cat","arguments":"/etc/shadow","pod":{"namespace":"dp-default-default-development-1a2b3c4d","name":"orders-development-5d8f7c6b9-x2k4p","pod_labels":{"openchoreo.dev/component":"orders","openchoreo.dev/environment":"development","openchoreo.dev/project":"default","tetragon.openchoreo.dev/secrets-guard":"audit"}}},"parent":{"binary":"/bin/runc"},"function_name":"security_file_open","args":[{"file_arg":{"path":"/etc/shadow","permission":"-rw-r-----"},"label":"file"}],"action":"KPROBE_ACTION_POST","policy_name":"openchoreo-secrets-guard"},"node_name":"node-1","time":"2026-12-08T21:11:20.374175621Z"}
```

This one is trimmed: real events also carry the process IDs, capabilities, namespaces, the full label set and the parent chain.

The logs module attributes these lines to the Tetragon pod, not to the component. Search by `pod_labels` inside the event to find a component's events.

The first process of a `kubectl exec` is reported as `runc` with no pod, because it has not joined the pod yet when it starts. Its events and kills show the node but not the component.

`tetragon-values.yaml` also caps export at 6000 events per minute per node, masks password and token flags in process arguments, and adds capabilities and namespaces to each event.

## Alerts

If you run the Prometheus Operator, set `tetragon.prometheus.serviceMonitor.enabled=true` and apply `prometheusrule-tetragon.yaml` with `-n <namespace>` where your rules are evaluated (the observability plane). You get an alert when:

- a guard matches, with the namespace, pod and binary,
- a policy fails to load on a node, or one of the six guards is not loaded there,
- an agent is down or a node has none,
- events are lost between the kernel and the agent, or dropped by the export rate limit.

A guard that did not load is silent: its pods look clean. A hook can be missing on a kernel, or renamed in a new one, so treat a load failure like the guard being off on that node.

## What it cannot see

Tetragon on the node sees processes that share the node's kernel.

| Runtime | What the guards see |
| --- | --- |
| runc (default) | Everything listed above, and enforce works. |
| Kata Containers | Nothing inside the pod. The pod runs its own kernel in a VM, the node sees only the hypervisor and virtiofsd. |
| gVisor | The gVisor Sentry, not the application. Use gVisor's own runtime monitoring. |

A guarded component on Kata or gVisor reports nothing, which looks the same as a clean one. Do not count those components as covered.

## Node requirements

- Linux 6.0 or later with BTF (`/sys/kernel/btf/vmlinux`), kprobes and BPF events, which current distribution and managed Kubernetes node images have. Read-only and image-based node operating systems work: Tetragon only writes to `/var/run`, `/var/log` and `/sys/fs/bpf`.
- Kernel lockdown off or in `integrity` mode. `confidentiality` mode blocks the kernel reads Tetragon depends on, and nothing loads.
- On nodes with SELinux enforcing, the agent may need `tetragon.securityContext.privileged=true` (or the `spc_t` type) to load eBPF programs, since it runs with capabilities and not privileged by default.
- Without multi-kprobe support (`CONFIG_FPROBE`), Tetragon attaches one kprobe per hooked function. The guards still work, but load more slowly and use more memory.
- Every hooked function must exist on the node's kernel. A missing one fails the whole policy on that node, which `TetragonPolicyNotLoaded` reports. `proc_sys_write` and `kernfs_fop_write_iter` are internal functions and the likeliest to change between kernels.
- The SIGKILL action works on any of these kernels. It needs neither BPF LSM nor `CONFIG_BPF_KPROBE_OVERRIDE`.

Check a node's kernel before you rely on a guard there:

```bash
kubectl debug node/<node> -it --image=busybox -- sh -c \
  'uname -r; ls /sys/kernel/btf/vmlinux; cat /host/sys/kernel/security/lockdown; cat /host/sys/fs/selinux/enforce 2>/dev/null; for f in create_user_ns proc_sys_write kernfs_fop_write_iter security_bprm_check security_file_open security_socket_connect security_mmap_file security_file_mprotect ping_init_sock; do grep -qw "$f" /host/proc/kallsyms && echo "$f ok" || echo "$f MISSING"; done'
```

## Cost

Every hooked call on a node runs the guard's eBPF program, guarded pod or not. For a pod without a guard label it stops after a cgroup lookup. The guards hook calls that are rare in a web service (exec, open of a file, connect, namespace and mount calls), not reads and writes. Tetragon's `tetragon_overhead_program_seconds_total` and `tetragon_overhead_program_runs_total` metrics give the measured time per hook on each node.

One shared policy per guard is a deliberate choice. A policy per component would load another copy of each program for every component, and every call on the node would run all of them.

## Limitations

- The tool lists match on the binary's path suffix, after symlinks are resolved. They catch common tools, not every name a distribution or an attacker gives them. Strict mode does not depend on names. A renamed copy (`/app/x` copied from `/bin/sh`) is not matched by the tool lists. The exec guard still catches it when it runs from `/tmp`, `/var/tmp`, `/dev/shm` or a memfd.
- Interpreters (python, node, perl, ruby, php) are not in the lists, since they are often the application itself. A `python -c` started from a shell is caught at the shell, but an interpreter reading its own environment or opening a connection is not.
- Credentials under other users' home directories and secrets mounted at custom paths are not in the secrets guard's list. Add prefixes to `policies/secrets-guard.yaml`.
- Tunnel clients are matched by name, from the projects in [awesome-tunneling](https://github.com/anderspitman/awesome-tunneling) plus DNS and ICMP tunnels. Names too generic to match on are left out (ligolo-ng's `agent` and `proxy`, n2n's `edge`, localtunnel's `lt`), as are tunnels that run as a script under an interpreter. A renamed copy outside the writable paths is not matched either.
- The egress guard covers `connect()` and `listen()`. UDP sent with `sendto` on an unconnected socket is not covered.
- Runtime sockets are matched on the path the caller passed to `connect()`, which the kernel has not resolved: a relative path, a symlink or a socket mounted at another path is not matched. Forbid hostPath mounts of these sockets at admission, with an admission policy or Pod Security `restricted`.
- Setting a file capability, and a rename, hard link or symlink of an `authorized_keys` file, are reported twice on overlayfs, once for the overlay file and once for the layer below.
- `setns` into a cgroup namespace and `keyctl` joining a session keyring are not reported, since runc does both for every `kubectl exec` and exec probe.
- With crun and the systemd cgroup driver, the container's processes run in a `container` cgroup below the container's own, and Tetragon reports their events without the pod name. The guards still apply.
- Policies apply once Tetragon has mapped the container to its pod through the Kubernetes API, about a second after the container starts. What a container runs before that is not matched.
- The secrets and egress guards do not match a binary run from a memfd: it has no path, and Tetragon never matches a binary without one. The exec guard matches a binary run from a memfd, so enforce it together with them.
- Renames and links into the tamper guard's paths are matched on the path inside the file's own filesystem, so only on overlayfs, the container's root filesystem with containerd and CRI-O. A root filesystem that is not overlayfs gets no rename or link checks for these paths, and a credential directory mounted as a volume (`/root/.ssh`) is covered for writes, but not for files moved or linked into it. `authorized_keys` of any user is matched on any filesystem.
- A memfd named `doublemapper` mapped executable without exec is not matched: .NET maps its JIT code from a memfd with that name. A binary run from it is matched. Anonymous memory made executable is not matched either, since every JIT runtime does it.
- CPU and cache timing side channels (Spectre-type reads, Rowhammer) run without system calls, so Tetragon cannot see them. Kernel mitigations and separate node pools for sensitive workloads are the controls there.
- Pod labels can be changed by anyone allowed to patch pods in the namespace, which would take a pod out of a guard. Keep that permission away from workloads.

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
| **OpenChoreo** | `>=1.3.x` | |
| **Tetragon** | `1.8.x` | `matchWorkloads` selectors and the `policy-mode` option |
| **Linux** | `>=6.0` | BTF required |
