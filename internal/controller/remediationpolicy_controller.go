/*
Copyright 2026 Harinder Singh.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	remediatorv1 "github.com/harin-singh/workload-remediator/api/v1"
)

// defaultRequeue is a safety-net poll so we still catch crash loops if a
// watch event is missed. Wait-clock deadlines can be shorter than this.
const defaultRequeue = 30 * time.Second

// systemNamespaces are skipped when a policy lists no namespaces.
var systemNamespaces = []string{"kube-system", "kube-public", "kube-node-lease"}

// RemediationPolicyReconciler reconciles a RemediationPolicy object.
type RemediationPolicyReconciler struct {
	client.Client
	Scheme *runtime.Scheme
	// Now is an optional clock. Tests can stub it; production leaves it nil.
	Now func() time.Time
}

func (r *RemediationPolicyReconciler) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// +kubebuilder:rbac:groups=remediator.harin-singh.dev,resources=remediationpolicies,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=remediator.harin-singh.dev,resources=remediationpolicies/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch;patch

// Reconcile is the heart of the controller. Kubernetes (via controller-runtime)
// calls it whenever a RemediationPolicy changes, whenever a watched Pod
// changes, or when a previous Result.RequeueAfter fires.
//
// The loop is: read the policy → list pods in its namespaces → decide
// (EvaluatePod) → patch annotations if needed → write status → requeue.
// We never delete or restart pods. We never write an annotation that is
// already present with the intended meaning, so a second reconcile is a no-op.
func (r *RemediationPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	now := r.now()

	var policy remediatorv1.RemediationPolicy
	if err := r.Get(ctx, req.NamespacedName, &policy); err != nil {
		if apierrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	if policy.Spec.Action != "" && policy.Spec.Action != remediatorv1.RemediationActionAnnotate {
		log.Info("unsupported action; skipping pods", "action", policy.Spec.Action)
		return ctrl.Result{}, r.patchStatus(ctx, &policy, 0, nil, now,
			metav1.ConditionFalse, "UnsupportedAction",
			fmt.Sprintf("action %q is not implemented", policy.Spec.Action))
	}

	pods, err := r.listTargetPods(ctx, &policy)
	if err != nil {
		return ctrl.Result{}, err
	}

	wait := time.Duration(policy.Spec.WaitMinutes) * time.Minute
	requeueAfter := defaultRequeue
	var flagged int32
	var lastAction *metav1.Time
	var patchErr error

	for i := range pods {
		pod := &pods[i]
		if annotation(pod, AnnotationFlaggedAt) != "" {
			flagged++
		}

		eval := EvaluatePod(pod, wait, now)
		if eval.RequeueAfter > 0 && eval.RequeueAfter < requeueAfter {
			requeueAfter = eval.RequeueAfter
		}
		if !eval.Observe && !eval.Flag {
			continue
		}

		if err := r.applyEvaluation(ctx, pod, eval, now); err != nil {
			log.Error(err, "failed to patch pod", "namespace", pod.Namespace, "name", pod.Name)
			patchErr = err
			continue
		}
		if eval.Flag {
			flagged++
			ts := metav1.NewTime(now)
			lastAction = &ts
			log.Info("flagged crashlooping pod",
				"namespace", pod.Namespace,
				"name", pod.Name,
				"reason", eval.Reason)
		}
		if eval.Observe {
			log.Info("started wait clock on crashlooping pod",
				"namespace", pod.Namespace,
				"name", pod.Name,
				"wait", wait.String())
		}
	}

	if err := r.patchStatus(ctx, &policy, flagged, lastAction, now,
		metav1.ConditionTrue, "ReconcileSuccess",
		fmt.Sprintf("watching crash-looping pods; flagged %d", flagged)); err != nil {
		return ctrl.Result{}, err
	}
	if patchErr != nil {
		return ctrl.Result{}, patchErr
	}
	return ctrl.Result{RequeueAfter: requeueAfter}, nil
}

func (r *RemediationPolicyReconciler) applyEvaluation(ctx context.Context, pod *corev1.Pod, eval Evaluation, now time.Time) error {
	base := pod.DeepCopy()
	if pod.Annotations == nil {
		pod.Annotations = map[string]string{}
	}
	changed := false
	if eval.Observe && pod.Annotations[AnnotationObservedAt] != now.UTC().Format(time.RFC3339) {
		// Only write when missing or invalid; EvaluatePod already decided that.
		pod.Annotations[AnnotationObservedAt] = now.UTC().Format(time.RFC3339)
		changed = true
	}
	if eval.Flag {
		stamp := now.UTC().Format(time.RFC3339)
		if pod.Annotations[AnnotationFlaggedAt] != stamp || pod.Annotations[AnnotationFlaggedReason] != eval.Reason {
			pod.Annotations[AnnotationFlaggedAt] = stamp
			pod.Annotations[AnnotationFlaggedReason] = eval.Reason
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return r.Patch(ctx, pod, client.MergeFrom(base))
}

func (r *RemediationPolicyReconciler) listTargetPods(ctx context.Context, policy *remediatorv1.RemediationPolicy) ([]corev1.Pod, error) {
	namespaces := policy.Spec.Namespaces
	if len(namespaces) == 0 {
		var all corev1.PodList
		if err := r.List(ctx, &all); err != nil {
			return nil, err
		}
		out := make([]corev1.Pod, 0, len(all.Items))
		for i := range all.Items {
			if policySelectsNamespace(policy, all.Items[i].Namespace) {
				out = append(out, all.Items[i])
			}
		}
		return out, nil
	}

	var out []corev1.Pod
	for _, ns := range namespaces {
		var list corev1.PodList
		if err := r.List(ctx, &list, client.InNamespace(ns)); err != nil {
			return nil, err
		}
		out = append(out, list.Items...)
	}
	return out, nil
}

func (r *RemediationPolicyReconciler) patchStatus(
	ctx context.Context,
	policy *remediatorv1.RemediationPolicy,
	flagged int32,
	lastAction *metav1.Time,
	now time.Time,
	condStatus metav1.ConditionStatus,
	reason, message string,
) error {
	orig := policy.DeepCopy()
	policy.Status.FlaggedPodCount = flagged
	policy.Status.ObservedGeneration = policy.Generation
	if lastAction != nil {
		policy.Status.LastActionTime = lastAction
	}
	meta.SetStatusCondition(&policy.Status.Conditions, metav1.Condition{
		Type:               "Ready",
		Status:             condStatus,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: policy.Generation,
		LastTransitionTime: metav1.NewTime(now),
	})
	if equality.Semantic.DeepEqual(orig.Status, policy.Status) {
		return nil
	}
	return r.Status().Update(ctx, policy)
}

func policySelectsNamespace(policy *remediatorv1.RemediationPolicy, ns string) bool {
	if len(policy.Spec.Namespaces) == 0 {
		return !slices.Contains(systemNamespaces, ns)
	}
	return slices.Contains(policy.Spec.Namespaces, ns)
}

// mapPodToPolicies turns a Pod event into Reconcile requests for every
// policy that selects that pod's namespace. Cluster-scoped policies have
// an empty request namespace.
func (r *RemediationPolicyReconciler) mapPodToPolicies(ctx context.Context, obj client.Object) []reconcile.Request {
	log := logf.FromContext(ctx)
	var policies remediatorv1.RemediationPolicyList
	if err := r.List(ctx, &policies); err != nil {
		log.Error(err, "failed to list RemediationPolicies while mapping pod event")
		return nil
	}
	ns := obj.GetNamespace()
	reqs := make([]reconcile.Request, 0, len(policies.Items))
	for i := range policies.Items {
		p := &policies.Items[i]
		if policySelectsNamespace(p, ns) {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Name: p.Name}})
		}
	}
	return reqs
}

// SetupWithManager sets up the controller with the Manager.
func (r *RemediationPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&remediatorv1.RemediationPolicy{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(r.mapPodToPolicies)).
		Named("remediationpolicy").
		Complete(r)
}
