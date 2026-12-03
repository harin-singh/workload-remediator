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
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// Annotation keys written on pods. Using a dedicated domain keeps them
// obvious in `kubectl describe pod` and avoids colliding with other tools.
const (
	// AnnotationObservedAt is bookkeeping: the first time this controller
	// saw the pod in CrashLoopBackOff. The waitMinutes clock starts here.
	AnnotationObservedAt = "remediator.harin-singh.dev/crashloop-observed-at"

	// AnnotationFlaggedAt is the actual remediation action in this version.
	AnnotationFlaggedAt = "remediator.harin-singh.dev/flagged-at"

	// AnnotationFlaggedReason is a human-readable explanation next to flagged-at.
	AnnotationFlaggedReason = "remediator.harin-singh.dev/flagged-reason"

	crashLoopBackOff = "CrashLoopBackOff"
)

// Evaluation is the pure decision for one pod. The reconciler turns this
// into Kubernetes API calls; this struct never talks to the API server.
type Evaluation struct {
	// Observe means: stamp crashloop-observed-at (the wait clock starts).
	Observe bool
	// Flag means: stamp flagged-at and flagged-reason (the annotate action).
	Flag bool
	// Reason is stored on the pod when Flag is true.
	Reason string
	// RequeueAfter is how long the controller should wait before looking
	// at this pod again. Zero means "no extra deadline from this pod".
	RequeueAfter time.Duration
}

// ShouldFlag is the interview-sized predicate: is this pod in CrashLoopBackOff
// past the wait, and not already annotated? It is a thin wrapper around
// EvaluatePod so unit tests can assert a boolean.
func ShouldFlag(pod *corev1.Pod, wait time.Duration, now time.Time) bool {
	return EvaluatePod(pod, wait, now).Flag
}

// EvaluatePod decides what, if anything, to write on a pod.
//
// Kubernetes does not put a timestamp on ContainerStateWaiting, so "how long
// has this been CrashLoopBackOff?" cannot be read from status alone.
// LastTerminationState.FinishedAt is the *last* crash, which stays recent
// while the kubelet is rapidly restarting the container — using it as the
// wait clock would never fire. Instead we stamp observed-at on first sight
// and measure from there.
//
// The function is idempotent: calling it twice with the same pod and the
// same now returns the same Evaluation. After Flag is applied, later calls
// return a zero Evaluation (nothing to do).
func EvaluatePod(pod *corev1.Pod, wait time.Duration, now time.Time) Evaluation {
	if pod == nil {
		return Evaluation{}
	}
	if pod.DeletionTimestamp != nil && !pod.DeletionTimestamp.IsZero() {
		return Evaluation{}
	}
	if annotation(pod, AnnotationFlaggedAt) != "" {
		return Evaluation{}
	}
	names := crashLoopingContainers(pod)
	if len(names) == 0 {
		return Evaluation{}
	}
	if wait < 0 {
		wait = 0
	}

	observedRaw := annotation(pod, AnnotationObservedAt)
	if observedRaw == "" {
		return Evaluation{
			Observe:      true,
			RequeueAfter: wait,
			Reason:       "first observation of CrashLoopBackOff",
		}
	}
	observed, err := time.Parse(time.RFC3339, observedRaw)
	if err != nil {
		// Self-heal a corrupt timestamp rather than getting stuck.
		return Evaluation{
			Observe:      true,
			RequeueAfter: wait,
			Reason:       "invalid crashloop-observed-at; restamping",
		}
	}

	elapsed := now.Sub(observed)
	if elapsed < wait {
		return Evaluation{RequeueAfter: wait - elapsed}
	}

	return Evaluation{
		Flag:   true,
		Reason: flagReason(names, wait),
	}
}

func flagReason(containerNames []string, wait time.Duration) string {
	return fmt.Sprintf(
		"container %s in CrashLoopBackOff for at least %s",
		strings.Join(containerNames, ","),
		wait,
	)
}

func crashLoopingContainers(pod *corev1.Pod) []string {
	var names []string
	names = appendCrashLooping(names, pod.Status.ContainerStatuses)
	names = appendCrashLooping(names, pod.Status.InitContainerStatuses)
	return names
}

func appendCrashLooping(names []string, statuses []corev1.ContainerStatus) []string {
	for i := range statuses {
		cs := statuses[i]
		if cs.State.Waiting != nil && cs.State.Waiting.Reason == crashLoopBackOff {
			names = append(names, cs.Name)
		}
	}
	return names
}

func annotation(pod *corev1.Pod, key string) string {
	if pod.Annotations == nil {
		return ""
	}
	return pod.Annotations[key]
}
