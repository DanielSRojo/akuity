package controller

import (
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/danielsrojo/akuity/api/v1alpha1"
)

const (
	configMap       = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"}}`
	serviceAccount  = `{"apiVersion":"v1","kind":"ServiceAccount","metadata":{"name":"a"}}`
	deployment      = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"a"}}`
	deploymentBeta  = `{"apiVersion":"apps/v1beta1","kind":"Deployment","metadata":{"name":"a"}}`
	otherDeployment = `{"apiVersion":"example.com/v1","kind":"Deployment","metadata":{"name":"a"}}`
	fixedNamespace  = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"b","namespace":"other"}}`
	missingKind     = `{"apiVersion":"v1","metadata":{"name":"a"}}`

	configMapID = "v1 ConfigMap a"
)

func classWith(entries ...string) *v1alpha1.NamespaceClass {
	class := &v1alpha1.NamespaceClass{}
	for _, entry := range entries {
		class.Spec.Resources = append(class.Spec.Resources, runtime.RawExtension{Raw: []byte(entry)})
	}
	return class
}

func identities(objects []*unstructured.Unstructured) []string {
	ids := make([]string, 0, len(objects))
	for _, obj := range objects {
		ids = append(ids, obj.GetAPIVersion()+" "+obj.GetKind()+" "+obj.GetName())
	}
	return ids
}

func indexes(invalid []InvalidEntry) []int {
	result := make([]int, 0, len(invalid))
	for _, entry := range invalid {
		result = append(result, entry.Index)
	}
	slices.Sort(result)
	return result
}

func TestCheckEntries(t *testing.T) {
	tests := []struct {
		name        string
		entries     []string
		wantValid   []string
		wantInvalid []int
	}{
		{
			name: "empty class",
		},
		{
			name:      "one entry",
			entries:   []string{configMap},
			wantValid: []string{configMapID},
		},
		{
			name:      "many entries keep their order",
			entries:   []string{serviceAccount, configMap, deployment},
			wantValid: []string{"v1 ServiceAccount a", configMapID, "apps/v1 Deployment a"},
		},
		{
			name:        "fixed namespace is rejected",
			entries:     []string{fixedNamespace, configMap},
			wantValid:   []string{configMapID},
			wantInvalid: []int{0},
		},
		{
			name:        "every duplicate is rejected",
			entries:     []string{configMap, serviceAccount, configMap},
			wantValid:   []string{"v1 ServiceAccount a"},
			wantInvalid: []int{0, 2},
		},
		{
			name:        "two versions of one group are duplicates",
			entries:     []string{deployment, deploymentBeta},
			wantInvalid: []int{0, 1},
		},
		{
			name:      "same kind and name in two groups are not duplicates",
			entries:   []string{deployment, otherDeployment},
			wantValid: []string{"apps/v1 Deployment a", "example.com/v1 Deployment a"},
		},
		{
			name:        "unparseable entry does not block the rest",
			entries:     []string{missingKind, configMap},
			wantValid:   []string{configMapID},
			wantInvalid: []int{0},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			valid, invalid := CheckEntries(classWith(test.entries...))

			if got := identities(valid); !slices.Equal(got, test.wantValid) {
				t.Errorf("valid = %v, want %v", got, test.wantValid)
			}
			if got := indexes(invalid); !slices.Equal(got, test.wantInvalid) {
				t.Errorf("invalid indexes = %v, want %v", got, test.wantInvalid)
			}
			for _, entry := range invalid {
				if entry.Reason == "" {
					t.Errorf("entry %d has no reason", entry.Index)
				}
			}
		})
	}
}

func TestInvalidEntryIdentifiesTheObject(t *testing.T) {
	_, invalid := CheckEntries(classWith(deployment, deploymentBeta, fixedNamespace))

	want := []InvalidEntry{
		{Index: 0, Group: "apps", Kind: kindDeployment, Name: "a"},
		{Index: 1, Group: "apps", Kind: kindDeployment, Name: "a"},
		{Index: 2, Group: "", Kind: kindConfigMap, Name: "b"},
	}
	for i := range invalid {
		invalid[i].Reason = ""
	}
	if !slices.Equal(invalid, want) {
		t.Errorf("invalid = %+v, want %+v", invalid, want)
	}
}

func TestInvalidEntryCollectsEveryReason(t *testing.T) {
	sameNameNoNamespace := `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"b"}}`

	_, invalid := CheckEntries(classWith(fixedNamespace, sameNameNoNamespace))

	want := []InvalidEntry{
		{Index: 0, Kind: kindConfigMap, Name: "b", Reason: "duplicate group, kind and name; metadata.namespace must not be set"},
		{Index: 1, Kind: kindConfigMap, Name: "b", Reason: "duplicate group, kind and name"},
	}
	if !slices.Equal(invalid, want) {
		t.Errorf("invalid = %+v, want %+v", invalid, want)
	}
}

func TestDesiredEntries(t *testing.T) {
	class := classWith(configMap, fixedNamespace)

	desired := DesiredEntries(class, "team-a")

	if got, want := identities(desired), []string{configMapID}; !slices.Equal(got, want) {
		t.Fatalf("desired = %v, want %v", got, want)
	}
	if got := desired[0].GetNamespace(); got != "team-a" {
		t.Errorf("namespace = %q, want %q", got, "team-a")
	}
	if got := string(class.Spec.Resources[0].Raw); got != configMap {
		t.Errorf("class entry was changed to %s", got)
	}
}
