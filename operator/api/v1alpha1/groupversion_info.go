package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	// GroupVersion is the group version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: "tmprl.pseudomuto.com", Version: "v1alpha1"}

	// SchemeBuilder collects the functions that add this group-version's types
	// to a scheme.
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)

	// AddToScheme adds the types in this group-version to the given scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// addKnownTypes registers every kind in this group-version. Add new kinds here.
func addKnownTypes(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion,
		&Site{},
		&SiteList{},
		&SiteHealth{},
		&SiteHealthList{},
		&Task{},
		&TaskList{},
		&TemporalCluster{},
		&TemporalClusterList{},
	)
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
