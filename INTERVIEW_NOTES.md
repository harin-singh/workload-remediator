# Interview notes

Short answers you can say out loud. The code lives in `internal/controller/`.

## What is the reconcile loop?

Kubernetes (through controller-runtime) calls `Reconcile` whenever something we watch changes, or when a previous `RequeueAfter` fires. Our job is not "run once"; it is "look at the world, move it toward the spec, and say when to look again."

For this project that means: load the `RemediationPolicy`, list pods in its namespaces, decide what to do with each pod, patch annotations if needed, write status, return `RequeueAfter`.

If Reconcile returns an error, the manager retries with backoff. If it returns `RequeueAfter: 30s`, we get another pass even if nothing was watched.

## What does idempotent mean here?

Applying the same reconcile to the same cluster state must not keep mutating objects.

`EvaluatePod` is a pure function of (pod, wait, now). After `flagged-at` is present it returns "do nothing." The reconciler also skips the patch if the annotation values would not change. So the second pass does not write a new timestamp and does not bump `resourceVersion` for fun.

That matters because reconcile can run twice for one event, after a crash, or after a leader election.

## Why requeue? Why not only watch?

Watches tell us "a pod changed" or "the policy changed." They do **not** tell us "it is now one minute later." The wait clock is time-based, so we return `RequeueAfter` equal to the remaining wait (or 30 seconds as a safety net).

Without that, a pod could sit in CrashLoopBackOff with `crashloop-observed-at` set and never get flagged until something else happened to it.

## What RBAC does this need, and why so little?

The controller is a client like any other. The API server only allows what the ServiceAccount's ClusterRole lists.

Markers on the reconciler generate `config/rbac/role.yaml`:

- `pods`: `get`, `list`, `watch`, `patch` — we must see pods and write annotations. We do **not** have `delete` or `update` of the full object, so a bug cannot kill workloads. (Patch is enough for annotations.)
- `remediationpolicies`: `get`, `list`, `watch`, `update`, `patch` — read the spec, write status.
- `remediationpolicies/status`: `get`, `update`, `patch`

No `secrets`, no `nodes`, no `deployments`. The demo `make run` uses *your* kubeconfig (often cluster-admin); in-cluster it uses the ServiceAccount.

## Why no finalizers?

A finalizer is a "do not delete this object until I clean up" lock. We would need one if deleting the policy had to un-annotate pods, or if we had created child objects that would otherwise leak.

This version does not create children and does not promise to clean annotations. Adding a finalizer without that cleanup would only make policies stuck in `Terminating`. So we leave it out.

## Why no owner references?

Owner references are how Kubernetes garbage-collects children when a parent dies (a ReplicaSet owns its Pods). We do not create pods; we only annotate pods that already have owners (a Deployment, Job, etc.). Pointing those pods at our cluster-scoped policy would be wrong: it could block deletion or fight the real owner. Cluster-scoped owners of namespaced objects are also a special case you should not use casually.

## How do we know a pod has been CrashLoopBackOff "long enough"?

`containerStatuses[].state.waiting` has a `reason` but **no timestamp**. `lastState.terminated.finishedAt` is the *most recent* crash, which stays fresh while kubelet is rapidly restarting, so it is a bad wait clock.

We stamp `remediator.harin-singh.dev/crashloop-observed-at` the first time we see CrashLoopBackOff, then compare `now - observed-at` to `waitMinutes`. That is slightly conservative (the wait starts when we notice, not when kubelet first backed off) and it survives controller restarts.

## What would you add for production?

- **Rate limiting / max concurrent patches** so a namespace of 2,000 crash-looping pods cannot hammer the API server. `workqueue` already rate-limits retries; we would also cap how many pods we patch per reconcile.
- **Metrics**: `remediator_flagged_pods`, reconcile duration, patch errors. controller-runtime exposes `/metrics` once we bind it.
- **Events**: `kubectl describe pod` should show `Flagged CrashLoopBackOff` from this controller, not only an annotation.
- **More actions, with rollback**: delete the pod (let the ReplicaSet recreate it), trigger a rollout, or cordon a node. Each needs a dry-run, a budget, and a way to stop (annotation, circuit breaker).
- **Log capture**: before delete, snapshot `kubectl logs --previous` to S3/GCS so the evidence is not lost.
- **Unflag / finalizer**: if the policy is deleted or the pod recovers, decide whether to remove annotations.
- **Leader election** for HA, plus disruption budgets so we never take action during a cluster upgrade unless allowed.
- **Admission / SSA**: a validating webhook so `waitMinutes` and `action` cannot be garbage; status via Server-Side Apply to avoid conflicts.

## How would you demo this in 3 minutes?

1. `make install run` against kind.
2. Apply `config/samples/crashloop-demo.yaml` and the sample policy.
3. Show CrashLoopBackOff on the pod, then `crashloop-observed-at`, then after a minute `flagged-at`.
4. Open `EvaluatePod` and the table test. Explain idempotency from the third reconcile in the envtest.
5. If asked "why not Kyverno?" — admission vs watch-and-remediate.
