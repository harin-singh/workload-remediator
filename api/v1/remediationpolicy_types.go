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

package v1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// RemediationAction is the action the controller takes on a matching pod.
// This first version only supports annotating the pod.
// +kubebuilder:validation:Enum=annotate
type RemediationAction string

const (
	// RemediationActionAnnotate writes a flagged-at annotation on the pod.
	// It does not delete, evict, or restart the pod.
	RemediationActionAnnotate RemediationAction = "annotate"
)

// RemediationPolicySpec is the desired state of RemediationPolicy.
type RemediationPolicySpec struct {
	// Namespaces is the list of namespaces this policy watches.
	// If empty, the policy applies to every namespace except kube-system,
	// kube-public, and kube-node-lease (those are skipped unless named here).
	// +optional
	// +listType=set
	Namespaces []string `json:"namespaces,omitempty"`

	// WaitMinutes is how long a container must stay in CrashLoopBackOff
	// before the controller takes action. The clock starts when this
	// controller first observes the crash loop (see the
	// remediator.harin-singh.dev/crashloop-observed-at annotation).
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=1440
	// +required
	WaitMinutes int32 `json:"waitMinutes"`

	// Action is the remediation to perform. Only "annotate" is implemented.
	// +kubebuilder:default=annotate
	// +required
	Action RemediationAction `json:"action"`
}

// RemediationPolicyStatus is the observed state of RemediationPolicy.
type RemediationPolicyStatus struct {
	// FlaggedPodCount is how many pods in the selected namespaces currently
	// carry the flagged-at annotation.
	FlaggedPodCount int32 `json:"flaggedPodCount"`

	// LastActionTime is when the controller last annotated a pod.
	// +optional
	LastActionTime *metav1.Time `json:"lastActionTime,omitempty"`

	// ObservedGeneration is the spec generation last processed successfully.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions represent the latest available observations of the policy.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=rempol
// +kubebuilder:printcolumn:name="WaitMinutes",type=integer,JSONPath=`.spec.waitMinutes`
// +kubebuilder:printcolumn:name="Action",type=string,JSONPath=`.spec.action`
// +kubebuilder:printcolumn:name="Flagged",type=integer,JSONPath=`.status.flaggedPodCount`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// RemediationPolicy watches CrashLoopBackOff pods and, after a wait,
// annotates them. It is cluster-scoped so one object can cover many namespaces.
type RemediationPolicy struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of RemediationPolicy
	// +required
	Spec RemediationPolicySpec `json:"spec"`

	// status defines the observed state of RemediationPolicy
	// +optional
	Status RemediationPolicyStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// RemediationPolicyList contains a list of RemediationPolicy
type RemediationPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []RemediationPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &RemediationPolicy{}, &RemediationPolicyList{})
		return nil
	})
}
