package controller

import (
	appsv1 "k8s.io/api/apps/v1"
)

// statefulSetRolledOut reports whether every replica runs the current pod
// template and is ready. Ready replicas alone do not say that: until the
// StatefulSet controller has observed a new template, they are still the pods
// of the old one.
func statefulSetRolledOut(sts *appsv1.StatefulSet) bool {
	replicas := int32(1)
	if sts.Spec.Replicas != nil {
		replicas = *sts.Spec.Replicas
	}
	return sts.Status.ObservedGeneration >= sts.Generation &&
		sts.Status.UpdatedReplicas == replicas &&
		sts.Status.ReadyReplicas == replicas &&
		sts.Status.CurrentRevision == sts.Status.UpdateRevision
}
