# workload-remediator

A small Kubernetes controller that watches for pods stuck in `CrashLoopBackOff` and, after a configurable wait, **annotates** them. It does not delete, evict, or restart anything.

The custom resource is cluster-scoped `RemediationPolicy` (`remediator.harin-singh.dev/v1`, short name `rempol`).

This repo is intentionally tiny: one API, one reconciler, one action (`annotate`). The goal is a controller you can read end-to-end, run locally, and explain.

## When to use this vs Kyverno or managed add-ons

Kyverno (and Gatekeeper) shine at **admission time**: they allow, deny, or mutate an object as it is created or updated. They are not a substitute for a control loop that keeps watching live pod status.

This controller exists for **ongoing watch-and-remediate**. CrashLoopBackOff is not an admission event; it appears later, in `pod.status`. A reconciler can notice that, wait, and act.

Managed add-ons (for example cluster autoscaler, managed node repair, or vendor "self-healing" features) operate at a different layer — nodes, ASGs, or the control plane itself. They will not stamp a policy-specific annotation on *your* crash-looping workload.

Use Kyverno to stop bad specs from entering the cluster. Use a controller like this when the object was valid at admission and then became unhealthy at runtime. A production remediator would grow more actions (delete, capture logs, page someone); this version only flags.

## Architecture (plain language)

```
kubectl / GitOps
       │
       ▼
RemediationPolicy  (cluster-scoped CR)
       │
       ▼
controller-runtime Manager
       │
       ├─ watches RemediationPolicy
       ├─ watches Pod (maps each pod event to matching policies)
       └─ Reconcile()
              │
              ├─ list pods in the policy's namespaces
              ├─ EvaluatePod()  (pure function: wait met? already flagged?)
              ├─ patch annotations if needed (idempotent)
              └─ update status, then requeue
```

**Reconcile loop, one sentence at a time:**

1. Kubernetes tells the manager "this policy (or a pod it cares about) changed."
2. Reconcile loads the policy. If it is gone, we stop.
3. We list pods in the selected namespaces.
4. For each pod we call `EvaluatePod` — no API calls, just data in / decision out.
5. If we have never seen this crash loop, we write `crashloop-observed-at` and requeue when `waitMinutes` is up.
6. If the wait has passed and the pod is not already flagged, we write `flagged-at` and `flagged-reason`.
7. We count flagged pods, write status, and requeue (either at the next wait deadline or in 30 seconds).

Idempotency: if the annotation we would write is already there, we skip the patch. Running Reconcile twice with the same cluster state changes nothing the second time.

We do **not** use finalizers or owner references. This controller does not create child objects and does not need to block policy deletion. Annotations are left in place if you delete the policy (a production follow-up could clean them up).

## Quick start

You need Go 1.26+, `kubectl`, and a cluster kubeconfig. Kind or a Talos Docker cluster both work. The controller runs **on your laptop** and talks to the cluster (`make run`); you do not have to build an image for the demo.

```bash
# Kind
kind create cluster --name remediator-demo
kubectl cluster-info

# Or Talos in Docker (instead of kind)
#   talosctl cluster create
#   talosctl kubeconfig ./talos.kubeconfig
#   export KUBECONFIG=$PWD/talos.kubeconfig

# Install the CRD, then run the controller against the current kubeconfig.
make install run
```

Leave that terminal running. In a second terminal:

```bash
# Demo workload + policy (waitMinutes: 1)
kubectl apply -f config/samples/crashloop-demo.yaml
kubectl apply -f config/samples/remediator_v1_remediationpolicy.yaml

# The pod should enter CrashLoopBackOff almost immediately.
kubectl -n remediator-demo get pod crashloop-demo
kubectl -n remediator-demo describe pod crashloop-demo | grep -A4 'State:'

# First the controller stamps the wait clock:
kubectl -n remediator-demo get pod crashloop-demo -o jsonpath='{.metadata.annotations.remediator\.harin-singh\.dev/crashloop-observed-at}{"\n"}'

# After about one minute the annotate action appears:
kubectl -n remediator-demo get pod crashloop-demo -o jsonpath='{.metadata.annotations}{"\n"}'
kubectl get rempol crashloop-annotate
kubectl get rempol crashloop-annotate -o yaml
```

You should see:

- `remediator.harin-singh.dev/crashloop-observed-at` shortly after the pod crash-loops
- `remediator.harin-singh.dev/flagged-at` and `flagged-reason` after `waitMinutes`
- `status.flaggedPodCount: 1` on the policy

Re-run `kubectl get pod ... -o jsonpath='{.metadata.annotations}'` a second time: the values stay the same.

### Useful Make targets

| Target | What it does |
| --- | --- |
| `make install` | Apply the CRD to the current cluster |
| `make run` | Run the manager locally (uses `~/.kube/config`) |
| `make test` | Unit tests + envtest |
| `make lint` | golangci-lint |
| `make build` | Compile `bin/manager` |
| `make uninstall` | Remove the CRD |

## Tests

```bash
make test
```

- `internal/controller/decision_test.go` — table-driven unit tests for "past the wait and not already annotated."
- `internal/controller/remediationpolicy_controller_test.go` — envtest: create a fake API server, reconcile a policy against a crash-looping pod, assert the annotation, reconcile again and assert a no-op.

## How this was built

Spec written by Harinder, scaffolded with Kubebuilder, implemented with an AI coding agent, reviewed by the author.

Scaffold: Kubebuilder v4.16.0 (`go/v4`), domain `harin-singh.dev`, cluster-scoped `RemediationPolicy`.

## Limitations of this version

- The only action is `annotate`. No delete, no rollout restart, no log capture.
- The wait clock starts when **this controller first sees** CrashLoopBackOff, not when kubelet first entered backoff. Kubernetes does not timestamp `state.waiting`.
- Recovered pods keep their annotations. Deleting the policy does not unflag pods.
- No leader-election is required for `make run`. Turn it on before you run two replicas.
- No Prometheus metrics, Kubernetes Events, or per-namespace rate limiting yet.

See [INTERVIEW_NOTES.md](INTERVIEW_NOTES.md) for short answers to the usual controller questions.
