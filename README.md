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

Requires a kubeconfig with read-only `list` and `watch` permissions on nodes
and on pods across all namespaces.

```sh
go build -o kutopo .
./kutopo                      # uses your current kubeconfig context
./kutopo --context my-cluster --port 8090
```

Then open <http://127.0.0.1:8090>. The map refreshes every 10 seconds. The
server binds localhost only — your kubeconfig's RBAC is the entire auth model,
exactly as with kubectl.

## The map doesn't lie to you

A pod's `phase` is written by its node's kubelet. When a node stops reporting,
its pods' phases freeze at the last report — a dead node happily shows a screen
full of "Running" pods forever. kutopo joins every pod against its node's
readiness and its `deletionTimestamp`:

- Pods on a missing or unready node render **gray with a dashed ring**.
  If a node disappears first, its pods remain under **Missing node** until
  the cache catches up. Pods awaiting placement appear under **Unscheduled**.
- Pods marked for deletion render as **terminating**, distinct from healthy ones.

This rule exists because of a real incident, not a thought experiment — see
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

- **V1:** `kubectl-` plugin naming, multi-OS release binaries, kind e2e,
  `docs/rbac.yaml` sample.
- **Post-V1:** krew distribution.
- **V2 (explicitly out of V1 scope):** SSE live push, namespace filtering,
  multi-cluster, in-cluster deployment mode with a real auth story.

## Design documents

Decisions are recorded as ADRs in [`docs/adr/`](docs/adr/).
