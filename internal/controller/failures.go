package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const FailuresAnnotation = "namespaceclass.akuity.io/failures"

type Failure struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

func failureReason(err error) string {
	if errors.Is(err, errConflict) {
		return "Unmanaged"
	}
	if reason := apierrors.ReasonForError(err); reason != metav1.StatusReasonUnknown {
		return string(reason)
	}
	return "Unknown"
}

func SetFailures(namespace metav1.Object, failures []Failure) error {
	annotations := namespace.GetAnnotations()
	if len(failures) == 0 {
		delete(annotations, FailuresAnnotation)
		namespace.SetAnnotations(annotations)
		return nil
	}
	value, err := json.Marshal(failures)
	if err != nil {
		return err
	}
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[FailuresAnnotation] = string(value)
	namespace.SetAnnotations(annotations)
	return nil
}

func readFailures(namespace metav1.Object) []Failure {
	var failures []Failure
	if err := json.Unmarshal([]byte(namespace.GetAnnotations()[FailuresAnnotation]), &failures); err != nil {
		return nil
	}
	return failures
}

func applyFailures(namespaces []corev1.Namespace) []string {
	affected := map[Failure][]string{}
	for _, namespace := range namespaces {
		for _, failure := range readFailures(&namespace) {
			affected[failure] = append(affected[failure], namespace.Name)
		}
	}
	messages := make([]string, 0, len(affected))
	for failure, names := range affected {
		messages = append(messages, fmt.Sprintf("%s %s: %s (namespaces: %d, for example %s)",
			failure.Kind, failure.Name, failure.Reason, len(names), slices.Min(names)))
	}
	slices.Sort(messages)
	return messages
}
