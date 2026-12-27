package controller

import (
	"strings"

	"github.com/danielsrojo/akuity/api/v1alpha1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
)

type InvalidEntry struct {
	Index  int
	Group  string
	Kind   string
	Name   string
	Reason string
}

type entryKey struct {
	groupKind schema.GroupKind
	name      string
}

func (e InvalidEntry) key() entryKey {
	return entryKey{
		groupKind: schema.GroupKind{
			Group: e.Group,
			Kind:  e.Kind,
		},
		name: e.Name,
	}
}

func skippedKeys(class *v1alpha1.NamespaceClass) sets.Set[entryKey] {
	_, invalid := CheckEntries(class)
	keys := sets.New[entryKey]()
	for _, entry := range invalid {
		keys.Insert(entry.key())
	}
	return keys
}

func keyOf(obj *unstructured.Unstructured) entryKey {
	return entryKey{
		groupKind: obj.GroupVersionKind().GroupKind(),
		name:      obj.GetName(),
	}
}

func CheckEntries(class *v1alpha1.NamespaceClass) ([]*unstructured.Unstructured, []InvalidEntry) {
	var invalid []InvalidEntry
	parsed := make([]*unstructured.Unstructured, len(class.Spec.Resources))
	seen := map[entryKey]int{}

	for i, raw := range class.Spec.Resources {
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(raw.Raw); err != nil {
			invalid = append(invalid, InvalidEntry{Index: i, Reason: err.Error()})
			continue
		}
		parsed[i] = obj
		seen[keyOf(obj)]++
	}

	var valid []*unstructured.Unstructured
	for i, obj := range parsed {
		if obj == nil {
			continue
		}

		var reasons []string
		if seen[keyOf(obj)] > 1 {
			reasons = append(reasons, "duplicate group, kind and name")
		}
		if obj.GetNamespace() != "" {
			reasons = append(reasons, "metadata.namespace must not be set")
		}

		if len(reasons) > 0 {
			invalid = append(invalid, InvalidEntry{
				Index:  i,
				Group:  obj.GroupVersionKind().Group,
				Kind:   obj.GetKind(),
				Name:   obj.GetName(),
				Reason: strings.Join(reasons, "; "),
			})
			continue
		}
		valid = append(valid, obj)
	}
	return valid, invalid
}

func DesiredEntries(class *v1alpha1.NamespaceClass, namespace string) []*unstructured.Unstructured {
	valid, _ := CheckEntries(class)
	for _, obj := range valid {
		obj.SetNamespace(namespace)
	}
	return valid
}
