package controller

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const InventoryAnnotation = "namespaceclass.akuity.io/inventory"

type InventoryEntry struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

func (e InventoryEntry) key() entryKey {
	return entryKey{
		groupKind: schema.FromAPIVersionAndKind(e.APIVersion, e.Kind).GroupKind(),
		name:      e.Name,
	}
}

func InventoryOf(objects []*unstructured.Unstructured) []InventoryEntry {
	entries := make([]InventoryEntry, 0, len(objects))
	for _, obj := range objects {
		entries = append(entries, InventoryEntry{
			APIVersion: obj.GetAPIVersion(),
			Kind:       obj.GetKind(),
			Name:       obj.GetName(),
		})
	}
	return entries
}

func Union(previous, desired []InventoryEntry) []InventoryEntry {
	return append(slices.Clone(desired), Stale(previous, desired)...)
}

func Stale(previous, desired []InventoryEntry) []InventoryEntry {
	wanted := map[entryKey]bool{}
	for _, entry := range desired {
		wanted[entry.key()] = true
	}

	var stale []InventoryEntry
	for _, entry := range previous {
		if !wanted[entry.key()] {
			stale = append(stale, entry)
		}
	}

	return stale
}

func ReadInventory(namespace metav1.Object) ([]InventoryEntry, error) {
	value, found := namespace.GetAnnotations()[InventoryAnnotation]
	if !found {
		return nil, nil
	}

	var entries []InventoryEntry
	if err := json.Unmarshal([]byte(value), &entries); err != nil {
		return nil, fmt.Errorf("annotation %s: %w", InventoryAnnotation, err)
	}

	return entries, nil
}

func SetInventory(namespace metav1.Object, entries []InventoryEntry) error {
	annotations := namespace.GetAnnotations()
	if len(entries) == 0 {
		delete(annotations, InventoryAnnotation)
		namespace.SetAnnotations(annotations)
		return nil
	}

	sorted := slices.SortedFunc(slices.Values(entries), func(a, b InventoryEntry) int {
		return cmp.Or(
			cmp.Compare(a.APIVersion, b.APIVersion),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Name, b.Name),
		)
	})

	value, err := json.Marshal(sorted)
	if err != nil {
		return err
	}

	if annotations == nil {
		annotations = map[string]string{}
	}

	annotations[InventoryAnnotation] = string(value)
	namespace.SetAnnotations(annotations)

	return nil
}
