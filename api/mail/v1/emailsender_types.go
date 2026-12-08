package v1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type DeletionPolicy string

const (
	DeletionPolicyRetain DeletionPolicy = "Retain"
	DeletionPolicyDelete DeletionPolicy = "Delete"
)

const (
	ConditionDomainVerified = "DomainVerified"
	ConditionReady          = "Ready"
)

type SecretKeyRef struct {
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// +kubebuilder:default=API_KEY
	// +optional
	Key string `json:"key,omitempty"`
}

type EmailSenderSpec struct {
	// +kubebuilder:validation:Pattern=`^([a-z0-9]([-a-z0-9]*[a-z0-9])?\.)+[a-z]{2,}$`
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="domain is immutable; create a new EmailSender instead"
	Domain string `json:"domain"`
	// +kubebuilder:validation:MinLength=3
	From string `json:"from"`
	// +optional
	APIKeySecretRef *SecretKeyRef `json:"apiKeySecretRef,omitempty"`
	// +kubebuilder:validation:Enum=Retain;Delete
	// +kubebuilder:default=Retain
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`
}

type EmailSenderStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=es
// +kubebuilder:printcolumn:name="Domain",type=string,JSONPath=`.spec.domain`
// +kubebuilder:printcolumn:name="Verified",type=string,JSONPath=`.status.conditions[?(@.type=="DomainVerified")].status`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type EmailSender struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   EmailSenderSpec   `json:"spec"`
	Status EmailSenderStatus `json:"status,omitempty"`
}

func (e *EmailSender) SecretName() string {
	return e.Name + "-email"
}

func (e *EmailSender) WantsAppSecret() bool {
	return e.Spec.APIKeySecretRef != nil
}

func (e *EmailSender) APIKeyField() string {
	if e.Spec.APIKeySecretRef == nil || e.Spec.APIKeySecretRef.Key == "" {
		return "API_KEY"
	}
	return e.Spec.APIKeySecretRef.Key
}

// +kubebuilder:object:root=true
type EmailSenderList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []EmailSender `json:"items"`
}

func init() {
	SchemeBuilder.Register(&EmailSender{}, &EmailSenderList{})
}
