# kutopo

**A node-centric topology map for Kubernetes clusters — one binary, your kubeconfig, a browser tab.**

kutopo draws your cluster the way SNMP tools drew networks: machines as boxes,
workloads as dots around them, everything color-coded by health. Not a resource
browser, not a workload-relationship graph — a spatial answer to *"what is
running on which node, and can I trust what I'm seeing?"*

> **Status: early development.** Pre-v0.1 — the walking skeleton works end-to-end
> against a live cluster, but expect sharp edges. Not yet distributed via krew.

![kutopo console view: a three-node kind cluster with its pods laid out in fixed grids, tree inventory on the left, status legend across the top](docs/screenshot.png)

## Quickstart

Requires a kubeconfig with `list` and `watch` permissions on nodes and
on pods across all namespaces. See [Read-only access](#read-only-access)
if your identity needs a grant.

```sh
go build -o kutopo .
./kutopo                      # uses your current kubeconfig context
./kutopo --context my-cluster --port 8090
```

Then open <http://127.0.0.1:8090>. The map refreshes every 10 seconds. The
server binds localhost only — your kubeconfig's RBAC is the entire auth model,
exactly as with kubectl.

### Read-only access

If the four [permission checks](#if-the-console-doesnt-start) already
return `yes`, skip this step. Otherwise, ask a cluster administrator to
review [docs/rbac.yaml](docs/rbac.yaml). The `kutopo-reader` ClusterRole
allows reading full node and pod objects across the cluster, including
pod specifications. It grants no writes or access to Secrets, pod logs
or exec.

The manifest defines only the role. An administrator can create it from
the repository root. Replace `admin-context` with the administrator's
context for the target cluster. If the role already exists, review its
rules before binding it.

```sh
kubectl --context admin-context create -f docs/rbac.yaml
```

Use a [ClusterRoleBinding](https://kubernetes.io/docs/reference/access-authn-authz/rbac/#rolebinding-and-clusterrolebinding)
to grant access across the cluster. Replace `viewer@example.com` with
the username reported by `kubectl auth whoami` in the viewer's context.

```sh
kubectl --context admin-context create clusterrolebinding kutopo-reader-viewer \
  --clusterrole=kutopo-reader --user='viewer@example.com'
```

Run the checks below as the viewer to verify access. To revoke this
grant, the administrator can remove the example binding. Other bindings
remain in effect.

```sh
kubectl --context admin-context delete clusterrolebinding kutopo-reader-viewer
```

Deleting the binding affects new requests. A running kutopo can keep
receiving updates until its existing watches close. Kutopo requests a
5–10 minute timeout for each watch, and Kubernetes checks permissions
again on reconnect. To stop updates immediately, stop the viewer's
kutopo process.

### If the console doesn't start

Kutopo waits up to 30 seconds for the node and pod caches to sync and both
watches to connect. Check the context named in the terminal error.

- **Forbidden** identifies the denied operation, resource and user when
  Kubernetes includes the user in its standard denial message. Check that
  this identity can list and watch nodes and pods cluster-wide.
- **Unauthorized** means the API server rejected the credentials. Refresh
  your login or check the credentials for that kubeconfig context.
- **Deadline exceeded** means startup didn't finish in time. Check the
  API endpoint and network connection, then retry. If a request failed,
  the message includes its cause.

Run these checks against the same context, adding `--context my-cluster`
if you selected one explicitly.

```sh
kubectl auth can-i list nodes
kubectl auth can-i watch nodes
kubectl auth can-i list pods --all-namespaces
kubectl auth can-i watch pods --all-namespaces
```

After startup, a disconnect leaves the last map visible with a stale
warning. Kutopo reconnects automatically and clears the warning when both
watches recover. If Kubernetes denies access during a reconnect, check
the terminal. Kutopo logs the first denial for each affected resource
and reports when its watch reconnects.

## Navigating the map

Use the arrows in the sidebar to expand or collapse a node. Double-click a
node on the map to see its pods in isolation. Click **cluster** to return.
Zoom in to reveal pod labels and use **Fit map** to bring the whole view
back on screen. Pods keep their slots within a group across refreshes.

If the first nonempty snapshot has more than 16 groups or 200 pods, the
map starts collapsed. Each summary shows the ready count and highlights
the highest-priority remaining pod state. Completed jobs appear in the
counts and leave a healthy node's border green. Hover for the full breakdown.
**Expand all** and **Collapse all** apply to the whole cluster.

We tested the layout in Chrome with synthetic snapshots of 3 nodes and
30 pods, 25 nodes and 500 pods, and 100 nodes and 5,000 pods. At the
largest size, use summaries and drill down to read individual pod names.
These sizes describe browser tests only. Live cluster capacity is unverified.

## The map doesn't lie to you

A pod can be Running while its readiness probe fails or a container keeps
restarting. The map shows **Ready** in green only when a Running pod has
`Ready=True` on a ready node. Select a pod to compare its health with the
raw phase, readiness condition and individual container reports.

- Pods on a missing or unready node render **gray with a dashed ring**.
  If a node disappears first, its pods remain under **Missing node** until
  the cache catches up. Pods awaiting placement appear under **Unscheduled**.
- **Stale** takes precedence over **Terminating**, which takes precedence
  over the last reported container state.
- A Running pod with `Ready=False` shows **Not Ready**. A readiness gate
  can keep it there even with all containers ready. Missing or unknown
  readiness shows **Unknown**.
- **CrashLoopBackOff**, **ImagePullBackOff** and **ErrImagePull** identify
  current failures in app or init containers. The details panel also shows
  previous exit reasons and codes when available.

The incident behind these rules and the full precedence order are in
[ADR-0002](docs/adr/ADR-0002-join-pod-phase-with-node-readiness.md).

## How it works

The Go binary embeds the UI and vis-network via `go:embed`. Client-go
**informers** keep an in-memory mirror of nodes and pods. Browser polls of
`/api/topology` read from memory. Client-go renews watches and can list
resources again when a watch breaks.

If either stream closes or fails to connect, `staleSince` records when the
interruption began. The UI warns on its next poll and keeps the warning
until both streams recover. A silent network stall can go undetected until
the connection reports a failure. See [ADR-0003](docs/adr/ADR-0003-informers-over-per-request-lists.md).

## Positioning

| Tool | What it shows | kutopo's difference |
|---|---|---|
| [KubeView](https://github.com/benc-uk/kubeview) | Workload relationships (Deployment → ReplicaSet → Pod → Service) | Node-centric: the *infrastructure* view |
| [Headlamp](https://headlamp.dev/) | General resource browser (SIG-UI recommended) | Purpose-built topology map, not a browser |
| [k9s](https://k9scli.io/) | Terminal tables and navigation | Complementary — k9s for hands, kutopo for eyes |
| Octant (archived 2023) | Local-binary + browser dashboard | The delivery model, revived, for topology |

## Roadmap

The [path to V1](ROADMAP.md) tracks the remaining work on the node map
and a proposal for Service and application views. [SCOPE.md](SCOPE.md)
defines what ships in V1.

- **V1:** `kubectl-` plugin naming, multi-OS release binaries and kind e2e.
- **Post-V1:** krew distribution.
- **V2 (explicitly out of V1 scope):** SSE live push, namespace filtering,
  multi-cluster, in-cluster deployment mode with a real auth story.

## Design documents

Decisions are recorded as ADRs in [`docs/adr/`](docs/adr/).
