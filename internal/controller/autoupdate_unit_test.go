package controller

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
	"github.com/paperclipinc/hermes-operator/internal/resources"
)

func TestRolledBackReason(t *testing.T) {
	// The pattern of Condition.reason in the CRD schema.
	valid := regexp.MustCompile(`^[A-Za-z]([A-Za-z0-9_,:]*[A-Za-z0-9_])?$`)
	for tag, want := range map[string]string{
		"v1.1.0":     "RolledBackFrom_v1_1_0",
		"1.5.0-rc.1": "RolledBackFrom_1_5_0_rc_1",
	} {
		assert.Equal(t, want, rolledBackReason(tag))
		assert.Regexp(t, valid, rolledBackReason(tag))
	}
}

func TestIsNewer(t *testing.T) {
	assert.True(t, isNewer("v1.1.0", "v1.0.0"))
	assert.False(t, isNewer("v1.0.0", "v1.0.0"))
	assert.False(t, isNewer("v1.9.0", "v2.0.0"), "a channel below the running version must not downgrade")
	assert.True(t, isNewer("v1.0.0", "nightly"))
}

func TestRemoveFailedPod(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	const broken, good = "example.com/agent:v1.1.0", "example.com/agent:v1.0.0"
	spec := func(image string) corev1.PodSpec {
		return corev1.PodSpec{Containers: []corev1.Container{
			{Name: "injected-sidecar", Image: "example.com/proxy:v1.1.0"},
			{Name: resources.AgentContainerName, Image: image},
		}}
	}

	for name, tc := range map[string]struct {
		failedTag, stsImage, podImage string
		observed                      int64
		deleted                       bool
	}{
		"pod still runs the failed tag":      {"v1.1.0", good, broken, 2, true},
		"pod already runs the previous tag":  {"v1.1.0", good, good, 2, false},
		"StatefulSet not back yet":           {"v1.1.0", broken, broken, 2, false},
		"StatefulSet change not observed":    {"v1.1.0", good, broken, 1, false},
		"no rollout has failed":              {"", good, broken, 2, false},
		"failed tag is an unrelated version": {"v1.0.9", good, broken, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			inst := &hermesv1.HermesInstance{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"}}
			inst.Status.AutoUpdate.LastFailedTag = tc.failedTag
			sts := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents", UID: "sts", Generation: 2},
				Status:     appsv1.StatefulSetStatus{ObservedGeneration: tc.observed},
			}
			sts.Spec.Template.Spec = spec(tc.stsImage)
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "demo-0", Namespace: "agents", UID: "pod"}, Spec: spec(tc.podImage)}
			require.NoError(t, controllerutil.SetControllerReference(sts, pod, scheme))

			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(sts, pod).Build()
			a := &AutoUpdateReconciler{Client: c, Recorder: record.NewFakeRecorder(1)}
			require.NoError(t, a.removeFailedPod(t.Context(), inst))

			err := c.Get(t.Context(), client.ObjectKeyFromObject(pod), &corev1.Pod{})
			assert.Equal(t, tc.deleted, apierrors.IsNotFound(err))
		})
	}
}
