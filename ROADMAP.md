# Path to V1

Kutopo's first release should answer **“What's running on this node, and
can I trust what the map shows?”** [SCOPE.md](SCOPE.md) defines the current
V1 commitment. The [broader 1.0 proposal](#a-broader-10-proposal) would
change that commitment and needs a separate decision.

## Current V1 release checklist

The embedded console, node and pod details, and informer cache are in place.
The checklist below turns the review of `5fa0d54` into testable outcomes.

### Make the map trustworthy during failures

- [x] **Watch recovery.** Interrupt the pod watch while the node watch
  stays healthy, then reverse the test. Keep the stale warning visible
  through repeated failed reconnects and gaps longer than 30 seconds.
  Clear it only after the affected stream recovers. See
  [store.go](store.go) and [ADR-0003](docs/adr/ADR-0003-informers-over-per-request-lists.md).
- [x] **Empty snapshots.** Start with no nodes or pods, then test removing
  the last pod from a populated cluster. Return empty arrays, show zero
  counts and clear old objects. Retry rendering if a previous render failed.
- [x] **Missing nodes.** Delete a node while its pods remain in the cache.
  Keep those pods visible and mark their reports stale. Distinguish them
  from pods waiting to be scheduled. See [topology.go](topology.go) and
  [ADR-0002](docs/adr/ADR-0002-join-pod-phase-with-node-readiness.md).

### Keep the console consistent

- [x] Refresh the open detail panel when the selected resource changes.
  Close it when the resource disappears.
- [x] Distinguish a Running pod with a failing Ready condition from a
  ready pod. Preserve stale and terminating status precedence.
- [x] Prevent adjacent rows from overlapping. The [console tests](tests/console.test.js)
  cover five nodes with 17 pods on the first node. The [map guide](README.md#navigating-the-map)
  records synthetic tests up to 100 nodes and 5,000 pods.
- [ ] Reduce movement when a group grows. Pods keep their slots within
  a group, but adding a line can shift every row below it. Replay the
  [17-to-29 pod scale-up](https://github.com/user-benjamin/kutopo/pull/21#issuecomment-7827761767)
  and measure how many surviving pods move while preserving clear spacing
  and the operator's zoom.
- [ ] Improve label readability on larger maps and narrow screens. Replay
  the [9- and 16-node cases](https://github.com/user-benjamin/kutopo/pull/26#issuecomment-8126924585)
  at 1600px and the four-node demo at 1024px. Test which labels to show
  at each zoom level while keeping failures visible and labels separate.

**Pod stability (optional follow-up after map scalability).** A pod in a
[crash loop](https://github.com/user-benjamin/kutopo/pull/19#issuecomment-7815028621)
can briefly report Ready and stay green on the map until the next poll.
Explore a separate indicator for repeated restarts while keeping the pod
color tied to current health.

### Ship the binary

- [x] Exercise [startup failures](startup_test.go) with missing permissions
  and an unreachable API server. Document [troubleshooting](README.md#if-the-console-doesnt-start)
  and verify recovery after a live disconnect.
- [x] Document cluster-wide `list` and `watch` permissions and explain
  watch reconnections in the quickstart.
- [x] Add a [read-only ClusterRole](docs/rbac.yaml) and document how to
  [grant, verify and revoke access](README.md#read-only-access).
- [x] Add [watch recovery tests](store_test.go), [snapshot tests](topology_test.go)
  and [console regression tests](tests/console.test.js) for failure cases.
- [x] Add a [kind end-to-end test](tests/kind.e2e.js) covering placement,
  readiness changes and deletion. See the [local instructions](CONTRIBUTING.md#end-to-end-test-on-kind).
- [ ] Package `kubectl-kutopo` with GoReleaser for the supported platforms.
  Verify plugin discovery, context selection and the embedded UI from
  the release artifacts. Submit to krew after V1.

## A broader 1.0 proposal

**Open question** — Should we keep the current node-centric V1 or ship
that scope as v0.1 and build a read-only troubleshooting console for 1.0?
The milestones below apply only to the second option. To adopt it,
follow the [contribution process](CONTRIBUTING.md) and amend
[SCOPE.md](SCOPE.md) before implementing features outside today's scope.

### What an operator could do

Select a failed node and see which applications lost replicas, which
Services lost ready endpoints, and which still have capacity elsewhere.
Start from a degraded Service and trace the same path back to the pods
and nodes. Keep the selection when switching views.

| View | Question | Evidence |
| --- | --- | --- |
| Infrastructure | Where is each replica running? | Pod placement, pod readiness and node conditions |
| Service | Which backends should match, and which are published as ready? | Service selectors, EndpointSlices and their conditions |
| Application | Which workloads belong together? | Namespace, application labels and controller ownership |

For example, if `payments` has two ready replicas on one node, show that
both share a failure domain. If the node stops reporting, flag both
replicas as stale. Show what the Service's EndpointSlices still report
alongside that warning. A stale report alone cannot establish an outage.

### How to build the relationships

Use one relationship model for all three views. Record the source of each
link so an operator can see why two objects appear connected.

- Group workloads within a namespace using `app.kubernetes.io/part-of`,
  `name`, `instance` and `component` under the same label prefix. Follow
  controller references from pods to their workloads. Keep ungrouped
  workloads discoverable when labels are missing.
- Compare a Service's selector with its published endpoints. Preserve
  Services without selectors and backends that have no matching pod.
  Show unavailable EndpointSlice data separately from zero endpoints.
- Labels establish membership. They cannot prove that one app calls
  another. If added later, distinguish dependencies declared through
  annotations from traffic observed through traces or network telemetry.

### Suggested milestones

| Version | What an operator can do |
| --- | --- |
| 0.1 | Install the plugin and rely on the node map through the failure cases above. |
| 0.2 | Search, narrow the view by namespace and keep a selection across refreshes. |
| 0.3 | Trace pods to Deployments, ReplicaSets, StatefulSets and DaemonSets. |
| 0.4 | Follow Ingress routes to Services and diagnose missing or unready endpoints. |
| 0.5 | Group workloads by application and switch between all three views. |
| 0.6 | Inspect readiness failures, Kubernetes events and optional CPU and memory usage. |
| 0.7 | Follow container logs on demand, inspect previous logs and copy context-aware kubectl commands. |
| 0.8 | Trace the impact of a failed node and spot replicas concentrated on one node. |
| 0.9 | Test large clusters, restricted permissions, accessibility and disconnected data sources. |
| 1.0 | Run the full investigation above on a documented set of supported Kubernetes versions and platforms. |

Keep the single local binary useful with node and pod access alone. If an
optional source is unavailable, identify the missing data in the affected
view and keep the rest of the console working.

### Beyond the proposed 1.0

- **Interactive access.** Keep command execution in the user's terminal
  for 1.0. Browser pod exec needs a security ADR covering authentication,
  origin checks, authorization and explicit opt-in. Evaluate node debugging
  separately because it can create a pod with host access.
- **History and traffic.** Prefer integrations with existing metrics, log
  and tracing systems for historical queries and observed dependencies.
  Keep log ingestion and long-term storage outside kutopo.
- **Deployment and delivery.** Revisit live push, multi-cluster views and
  in-cluster hosting independently of the local troubleshooting workflow.
