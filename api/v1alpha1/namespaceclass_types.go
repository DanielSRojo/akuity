package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// NamespaceClassSpec defines the desired state of NamespaceClass
type NamespaceClassSpec struct {
	// Resources are the objects created in every namespace of this class.
	// Each entry is a complete manifest of a namespaced kind that the controller
	// has RBAC permission to manage. It needs apiVersion, kind and metadata.name,
	// and must not set metadata.namespace. The controller skips cluster-scoped
	// kinds, and all entries that share the same group, kind and name.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:items:XEmbeddedResource
	// +kubebuilder:validation:MaxItems=35
	// +kubebuilder:validation:XValidation:rule="self.all(e, has(e.metadata) && has(e.metadata.name) && e.metadata.name != '')",message="each resource must have a non-empty metadata.name"
	Resources []runtime.RawExtension `json:"resources,omitempty"`
}

// NamespaceClassStatus defines the observed state of NamespaceClass.
type NamespaceClassStatus struct {
	// ObservedGeneration is the most recent generation observed for this NamespaceClass.
	// It corresponds to the resource's metadata.generation.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// NamespaceCount is the number of namespaces currently using this class.
	// +optional
	NamespaceCount int32 `json:"namespaceCount,omitempty"`

	// conditions represent the current state of the NamespaceClass resource.
	//
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=nsc

// NamespaceClass is the Schema for the namespaceclasses API
type NamespaceClass struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of NamespaceClass
	// +required
	Spec NamespaceClassSpec `json:"spec"`

	// status defines the observed state of NamespaceClass
	// +optional
	Status NamespaceClassStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// NamespaceClassList contains a list of NamespaceClass
type NamespaceClassList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []NamespaceClass `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &NamespaceClass{}, &NamespaceClassList{})
		return nil
	})
}
