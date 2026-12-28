package controller

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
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

func TestRemoveFailedPods(t *testing.T) {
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
		failedTag, stsImage string
		podImages           []string // by ordinal
		observed            int64
		remaining           []string
	}{
		"pod still runs the failed tag":      {"v1.1.0", good, []string{broken}, 2, nil},
		"pod already runs the previous tag":  {"v1.1.0", good, []string{good}, 2, []string{"demo-0"}},
		"StatefulSet not back yet":           {"v1.1.0", broken, []string{broken}, 2, []string{"demo-0"}},
		"StatefulSet change not observed":    {"v1.1.0", good, []string{broken}, 1, []string{"demo-0"}},
		"no rollout has failed":              {"", good, []string{broken}, 2, []string{"demo-0"}},
		"failed tag is an unrelated version": {"v1.0.9", good, []string{broken}, 2, []string{"demo-0"}},
		"only the highest ordinal failed":    {"v1.1.0", good, []string{good, broken}, 2, []string{"demo-0"}},
		"every replica runs the failed tag":  {"v1.1.0", good, []string{broken, broken}, 2, nil},
	} {
		t.Run(name, func(t *testing.T) {
			inst := &hermesv1.HermesInstance{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"}}
			inst.Status.AutoUpdate.LastFailedTag = tc.failedTag
			sts := &appsv1.StatefulSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents", UID: "sts", Generation: 2},
				Status:     appsv1.StatefulSetStatus{ObservedGeneration: tc.observed},
			}
			sts.Spec.Template.Spec = spec(tc.stsImage)
			pod := func(name, image string) *corev1.Pod {
				return &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "agents", UID: types.UID(name), Labels: resources.LabelsForInstance(inst)},
					Spec:       spec(image),
				}
			}
			// Same labels and the failed tag, but not a pod of the StatefulSet.
			objs := []client.Object{sts, pod("foreign", broken)}
			for ordinal, image := range tc.podImages {
				p := pod(fmt.Sprintf("demo-%d", ordinal), image)
				require.NoError(t, controllerutil.SetControllerReference(sts, p, scheme))
				objs = append(objs, p)
			}

			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
			a := &AutoUpdateReconciler{Client: c, Recorder: record.NewFakeRecorder(len(objs))}
			require.NoError(t, a.removeFailedPods(t.Context(), inst))

			pods := &corev1.PodList{}
			require.NoError(t, c.List(t.Context(), pods))
			var names []string
			for _, p := range pods.Items {
				names = append(names, p.Name)
			}
			assert.ElementsMatch(t, append([]string{"foreign"}, tc.remaining...), names)
		})
	}
}

func TestCountProbeFailures(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	event := func(kind, name, reason string) client.Object {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: strings.ToLower(kind + "-" + name + "-" + reason), Namespace: "agents"},
			InvolvedObject: corev1.ObjectReference{Kind: kind, Name: name},
			Reason:         reason,
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		event("Pod", "demo-0", "Unhealthy"),
		event("Pod", "demo-1", "Unhealthy"),
		event("Pod", "demo-1", "FailedMount"),
		event("Pod", "demo-1", "Pulled"),
		event("Pod", "demo-honcho-5d9f8-x2x7q", "Unhealthy"),
		event("Pod", "demo-2-0", "Unhealthy"), // a pod of the instance "demo-2"
		event("StatefulSet", "demo-1", "Unhealthy"),
	).Build()

	inst := &hermesv1.HermesInstance{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"}}
	count, err := (&AutoUpdateReconciler{Client: c}).countProbeFailures(t.Context(), inst)
	require.NoError(t, err)
	assert.Equal(t, int32(2), count, "the two events of demo-1, without the one of demo-0")
}
