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
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	remediatorv1 "github.com/harin-singh/workload-remediator/api/v1"
)

func TestShouldFlag(t *testing.T) {
	now := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	wait := 5 * time.Minute
	observedLongAgo := now.Add(-10 * time.Minute).Format(time.RFC3339)
	observedRecently := now.Add(-1 * time.Minute).Format(time.RFC3339)

	tests := []struct {
		name string
		pod  *corev1.Pod
		want bool
	}{
		{
			name: "crashloop past wait and not annotated",
			pod: crashloopPod(map[string]string{
				AnnotationObservedAt: observedLongAgo,
			}),
			want: true,
		},
		{
			name: "already flagged is a no-op even if still crashlooping",
			pod: crashloopPod(map[string]string{
				AnnotationObservedAt: observedLongAgo,
				AnnotationFlaggedAt:  observedLongAgo,
			}),
			want: false,
		},
		{
			name: "crashlooping but wait has not elapsed",
			pod: crashloopPod(map[string]string{
				AnnotationObservedAt: observedRecently,
			}),
			want: false,
		},
		{
			name: "crashlooping but wait clock has not started",
			pod:  crashloopPod(nil),
			want: false,
		},
		{
			name: "running container is not flagged",
			pod:  runningPod(nil),
			want: false,
		},
		{
			name: "deleting pod is not flagged",
			pod: crashloopPod(map[string]string{
				AnnotationObservedAt: observedLongAgo,
			}, deleting()),
			want: false,
		},
		{
			name: "invalid observed-at is not flagged; controller restamps instead",
			pod: crashloopPod(map[string]string{
				AnnotationObservedAt: "not-a-timestamp",
			}),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ShouldFlag(tt.pod, wait, now)
			if got != tt.want {
				t.Fatalf("ShouldFlag() = %v, want %v (eval=%+v)", got, tt.want, EvaluatePod(tt.pod, wait, now))
			}
		})
	}
}

func TestEvaluatePodIdempotent(t *testing.T) {
	now := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	wait := 5 * time.Minute
	pod := crashloopPod(map[string]string{
		AnnotationObservedAt: now.Add(-10 * time.Minute).Format(time.RFC3339),
	})

	first := EvaluatePod(pod, wait, now)
	second := EvaluatePod(pod, wait, now)
	if first != second {
		t.Fatalf("EvaluatePod is not idempotent: first=%+v second=%+v", first, second)
	}
	if !first.Flag {
		t.Fatalf("expected Flag on a past-wait crashlooping pod")
	}

	// After the annotation exists, a second pass must do nothing.
	pod.Annotations[AnnotationFlaggedAt] = now.Format(time.RFC3339)
	pod.Annotations[AnnotationFlaggedReason] = first.Reason
	after := EvaluatePod(pod, wait, now)
	if after.Flag || after.Observe {
		t.Fatalf("already-flagged pod should be a no-op, got %+v", after)
	}
}

func TestPolicySelectsNamespace(t *testing.T) {
	allNs := &remediatorv1.RemediationPolicy{}
	listed := &remediatorv1.RemediationPolicy{
		Spec: remediatorv1.RemediationPolicySpec{Namespaces: []string{"workloads", "kube-system"}},
	}

	if !policySelectsNamespace(allNs, "default") {
		t.Fatal("empty namespace list should select default")
	}
	if policySelectsNamespace(allNs, "kube-system") {
		t.Fatal("empty namespace list should skip kube-system")
	}
	if !policySelectsNamespace(listed, "workloads") {
		t.Fatal("explicit list should select workloads")
	}
	if !policySelectsNamespace(listed, "kube-system") {
		t.Fatal("explicit list should allow kube-system when named")
	}
	if policySelectsNamespace(listed, "other") {
		t.Fatal("explicit list should not select other")
	}
}

func TestEvaluatePodObserveThenWait(t *testing.T) {
	now := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	wait := 5 * time.Minute
	pod := crashloopPod(nil)

	eval := EvaluatePod(pod, wait, now)
	if !eval.Observe || eval.Flag {
		t.Fatalf("first sight should Observe, not Flag: %+v", eval)
	}
	if eval.RequeueAfter != wait {
		t.Fatalf("RequeueAfter = %s, want %s", eval.RequeueAfter, wait)
	}
}

type podOpt func(*corev1.Pod)

func deleting() podOpt {
	return func(p *corev1.Pod) {
		ts := metav1.NewTime(time.Now())
		p.DeletionTimestamp = &ts
	}
}

func crashloopPod(anns map[string]string, opts ...podOpt) *corev1.Pod {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "boom",
			Namespace:   "default",
			Annotations: anns,
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "boom",
				State: corev1.ContainerState{
					Waiting: &corev1.ContainerStateWaiting{Reason: crashLoopBackOff},
				},
				RestartCount: 4,
			}},
		},
	}
	for _, opt := range opts {
		opt(pod)
	}
	return pod
}

func runningPod(anns map[string]string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "ok",
			Namespace:   "default",
			Annotations: anns,
		},
		Status: corev1.PodStatus{
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "boom",
				State: corev1.ContainerState{
					Running: &corev1.ContainerStateRunning{},
				},
			}},
		},
	}
}
