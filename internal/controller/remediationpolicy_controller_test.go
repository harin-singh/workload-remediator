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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	remediatorv1 "github.com/harin-singh/workload-remediator/api/v1"
)

var _ = Describe("RemediationPolicy Controller", func() {
	const (
		policyName = "crashloop-annotate-test"
		podName    = "crashloop-pod"
		namespace  = "default"
	)

	ctx := context.Background()

	policyKey := types.NamespacedName{Name: policyName}
	podKey := types.NamespacedName{Name: podName, Namespace: namespace}

	fixedNow := time.Date(2026, 12, 2, 18, 0, 0, 0, time.UTC)

	newReconciler := func() *RemediationPolicyReconciler {
		return &RemediationPolicyReconciler{
			Client: k8sClient,
			Scheme: k8sClient.Scheme(),
			Now:    func() time.Time { return fixedNow },
		}
	}

	BeforeEach(func() {
		By("creating the RemediationPolicy")
		policy := &remediatorv1.RemediationPolicy{}
		err := k8sClient.Get(ctx, policyKey, policy)
		if err != nil && errors.IsNotFound(err) {
			policy = &remediatorv1.RemediationPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: policyName},
				Spec: remediatorv1.RemediationPolicySpec{
					Namespaces:  []string{namespace},
					WaitMinutes: 5,
					Action:      remediatorv1.RemediationActionAnnotate,
				},
			}
			Expect(k8sClient.Create(ctx, policy)).To(Succeed())
		}
	})

	AfterEach(func() {
		By("cleaning up the pod")
		pod := &corev1.Pod{}
		err := k8sClient.Get(ctx, podKey, pod)
		if err == nil {
			Expect(k8sClient.Delete(ctx, pod)).To(Succeed())
		}

		By("cleaning up the policy")
		policy := &remediatorv1.RemediationPolicy{}
		err = k8sClient.Get(ctx, policyKey, policy)
		if err == nil {
			Expect(k8sClient.Delete(ctx, policy)).To(Succeed())
		}
	})

	It("stamps observed-at, then flags after the wait, and is a no-op the second time", func() {
		By("creating a CrashLoopBackOff pod with no annotations")
		Expect(createCrashLoopPod(ctx, podName, namespace, nil)).To(Succeed())

		reconciler := newReconciler()

		By("first reconcile starts the wait clock")
		_, err := reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: policyKey})
		Expect(err).NotTo(HaveOccurred())

		pod := &corev1.Pod{}
		Expect(k8sClient.Get(ctx, podKey, pod)).To(Succeed())
		Expect(pod.Annotations).To(HaveKey(AnnotationObservedAt))
		Expect(pod.Annotations).NotTo(HaveKey(AnnotationFlaggedAt))
		Expect(pod.Annotations[AnnotationObservedAt]).To(Equal(fixedNow.UTC().Format(time.RFC3339)))

		By("rewinding observed-at so the wait has elapsed")
		base := pod.DeepCopy()
		pod.Annotations[AnnotationObservedAt] = fixedNow.Add(-10 * time.Minute).UTC().Format(time.RFC3339)
		Expect(k8sClient.Patch(ctx, pod, client.MergeFrom(base))).To(Succeed())

		By("second reconcile applies the annotate action")
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: policyKey})
		Expect(err).NotTo(HaveOccurred())

		Expect(k8sClient.Get(ctx, podKey, pod)).To(Succeed())
		Expect(pod.Annotations[AnnotationFlaggedAt]).To(Equal(fixedNow.UTC().Format(time.RFC3339)))
		Expect(pod.Annotations[AnnotationFlaggedReason]).To(ContainSubstring("CrashLoopBackOff"))
		flaggedAt := pod.Annotations[AnnotationFlaggedAt]
		reason := pod.Annotations[AnnotationFlaggedReason]

		By("third reconcile does not change the annotations")
		_, err = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: policyKey})
		Expect(err).NotTo(HaveOccurred())
		Expect(k8sClient.Get(ctx, podKey, pod)).To(Succeed())
		Expect(pod.Annotations[AnnotationFlaggedAt]).To(Equal(flaggedAt))
		Expect(pod.Annotations[AnnotationFlaggedReason]).To(Equal(reason))

		By("status reports the flagged pod")
		policy := &remediatorv1.RemediationPolicy{}
		Expect(k8sClient.Get(ctx, policyKey, policy)).To(Succeed())
		Expect(policy.Status.FlaggedPodCount).To(Equal(int32(1)))
		Expect(policy.Status.LastActionTime).NotTo(BeNil())
	})
})

func createCrashLoopPod(ctx context.Context, name, namespace string, anns map[string]string) error {
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   namespace,
			Annotations: anns,
		},
		Spec: corev1.PodSpec{
			RestartPolicy: corev1.RestartPolicyAlways,
			Containers: []corev1.Container{{
				Name:  "boom",
				Image: "busybox:1.36",
			}},
		},
	}
	if err := k8sClient.Create(ctx, pod); err != nil {
		return err
	}
	pod.Status.Phase = corev1.PodRunning
	pod.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: "boom",
		State: corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Reason: crashLoopBackOff},
		},
		RestartCount: 3,
	}}
	return k8sClient.Status().Update(ctx, pod)
}
