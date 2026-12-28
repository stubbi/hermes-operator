package controller

import (
	"testing"

	"github.com/stretchr/testify/assert"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestStatefulSetRolledOut(t *testing.T) {
	done := appsv1.StatefulSetStatus{ObservedGeneration: 2, UpdatedReplicas: 1, ReadyReplicas: 1, CurrentRevision: "b", UpdateRevision: "b"}
	cases := []struct {
		name   string
		change func(*appsv1.StatefulSetStatus)
		want   bool
	}{
		{"finished", func(*appsv1.StatefulSetStatus) {}, true},
		{"new template not observed yet", func(s *appsv1.StatefulSetStatus) { s.ObservedGeneration = 1 }, false},
		{"old pod still ready", func(s *appsv1.StatefulSetStatus) { s.UpdatedReplicas = 0; s.CurrentRevision = "a" }, false},
		{"new pod not ready", func(s *appsv1.StatefulSetStatus) { s.ReadyReplicas = 0 }, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sts := &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Generation: 2}, Status: done}
			sts.Spec.Replicas = Ptr(int32(1))
			tc.change(&sts.Status)
			assert.Equal(t, tc.want, statefulSetRolledOut(sts))
		})
	}
}
