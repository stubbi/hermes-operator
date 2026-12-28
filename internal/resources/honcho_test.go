package resources

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

func instWithHoncho(h hermesv1.HonchoSpec) *hermesv1.HermesInstance {
	return &hermesv1.HermesInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"},
		Spec:       hermesv1.HermesInstanceSpec{ProfileStore: hermesv1.ProfileStoreSpec{Honcho: h}},
	}
}

func TestHonchoNaming(t *testing.T) {
	inst := instWithHoncho(hermesv1.HonchoSpec{Enabled: Ptr(true)})
	assert.Equal(t, "demo-honcho", HonchoServiceName(inst))
	assert.Equal(t, "demo-honcho", HonchoDeploymentName(inst))
	assert.Equal(t, "demo-honcho-data", HonchoPVCName(inst))
}

func TestBuildHonchoPVC_Defaults(t *testing.T) {
	inst := instWithHoncho(hermesv1.HonchoSpec{
		Enabled:     Ptr(true),
		Persistence: hermesv1.HonchoPersistenceSpec{Enabled: Ptr(true)},
	})
	pvc := BuildHonchoPVC(inst)
	assert.Equal(t, "demo-honcho-data", pvc.Name)
	assert.Equal(t, resource.MustParse("5Gi"), pvc.Spec.Resources.Requests[corev1.ResourceStorage])
	assert.Equal(t, []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, pvc.Spec.AccessModes)
}

func TestBuildHonchoService(t *testing.T) {
	inst := instWithHoncho(hermesv1.HonchoSpec{Enabled: Ptr(true)})
	svc := BuildHonchoService(inst)
	assert.Equal(t, "demo-honcho", svc.Name)
	assert.NotEqual(t, corev1.ClusterIPNone, svc.Spec.ClusterIP, "regular ClusterIP, not headless")
	assert.Equal(t, "demo-honcho", svc.Spec.Selector["app.kubernetes.io/instance"])
	assert.Equal(t, "honcho", svc.Spec.Selector["app.kubernetes.io/name"])
	assert.Len(t, svc.Spec.Ports, 1)
	assert.Equal(t, int32(8000), svc.Spec.Ports[0].Port)
}

func TestBuildHonchoDeployment(t *testing.T) {
	env := []corev1.EnvVar{{Name: "DB_CONNECTION_URI", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
		LocalObjectReference: corev1.LocalObjectReference{Name: "honcho-db"}, Key: "uri",
	}}}}
	envFrom := []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "honcho-model"},
	}}}
	inst := instWithHoncho(hermesv1.HonchoSpec{
		Enabled: Ptr(true),
		Image:   hermesv1.HonchoImageSpec{Repository: "ghcr.io/plastic-labs/honcho", Tag: "v3.8.0"},
		Env:     env,
		EnvFrom: envFrom,
	})
	dep := BuildHonchoDeployment(inst)
	assert.Equal(t, "demo-honcho", dep.Name)
	pod := dep.Spec.Template.Spec
	assert.Equal(t, corev1.RestartPolicyAlways, pod.RestartPolicy)
	assert.Equal(t, corev1.DNSClusterFirst, pod.DNSPolicy)
	assert.Equal(t, int32(10), *dep.Spec.RevisionHistoryLimit)
	assert.NotNil(t, dep.Spec.ProgressDeadlineSeconds)

	require.Len(t, pod.InitContainers, 1)
	require.Len(t, pod.Containers, 2)
	migrate, api, worker := pod.InitContainers[0], pod.Containers[0], pod.Containers[1]
	assert.Equal(t, []string{"python", "scripts/provision_db.py"}, migrate.Command)
	assert.Equal(t, "honcho", api.Name)
	assert.Empty(t, api.Command, "the image starts the API")
	assert.Equal(t, "/health", api.ReadinessProbe.HTTPGet.Path)
	assert.Equal(t, []string{"python", "-m", "src.deriver"}, worker.Command)
	for _, c := range []corev1.Container{migrate, api, worker} {
		assert.Equal(t, "ghcr.io/plastic-labs/honcho:v3.8.0", c.Image, c.Name)
		assert.Equal(t, env, c.Env, c.Name)
		assert.Equal(t, envFrom, c.EnvFrom, c.Name)
		assert.True(t, *c.SecurityContext.ReadOnlyRootFilesystem, c.Name)
	}
}

// Without persistence there is no claim, and a pod that mounts it stays Pending.
func TestBuildHonchoDeployment_MountsTheClaimOnlyWithPersistence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled *bool
		want    bool
	}{{"unset", nil, true}, {"on", Ptr(true), true}, {"off", Ptr(false), false}} {
		t.Run(tc.name, func(t *testing.T) {
			pod := BuildHonchoDeployment(instWithHoncho(hermesv1.HonchoSpec{
				Enabled:     Ptr(true),
				Persistence: hermesv1.HonchoPersistenceSpec{Enabled: tc.enabled},
			})).Spec.Template.Spec
			mounted := slices.ContainsFunc(pod.Containers[0].VolumeMounts, func(m corev1.VolumeMount) bool {
				return m.Name == "honcho-data" && m.MountPath == "/data"
			})
			claimed := slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool {
				return v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == "demo-honcho-data"
			})
			assert.Equal(t, tc.want, mounted, "mount")
			assert.Equal(t, tc.want, claimed, "claim")
		})
	}
}

func TestHonchoImageRef(t *testing.T) {
	const published = "ghcr.io/plastic-labs/honcho"
	for _, tc := range []struct {
		name  string
		image hermesv1.HonchoImageSpec
		want  string
	}{
		{"unset", hermesv1.HonchoImageSpec{}, published + ":v3.9.0"},
		{"old default, stored before the upgrade", hermesv1.HonchoImageSpec{Repository: published, Tag: "0.1.0"}, published + ":v3.9.0"},
		{"own tag", hermesv1.HonchoImageSpec{Repository: published, Tag: "v3.8.0"}, published + ":v3.8.0"},
		{"own repository", hermesv1.HonchoImageSpec{Repository: "registry.example.com/honcho", Tag: "0.1.0"}, "registry.example.com/honcho:0.1.0"},
	} {
		assert.Equal(t, tc.want, honchoImageRef(hermesv1.HonchoSpec{Image: tc.image}), tc.name)
	}
}

func TestBuildHonchoConsumerEnv(t *testing.T) {
	inst := instWithHoncho(hermesv1.HonchoSpec{
		Enabled: Ptr(true),
		APIKeySecretRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: "honcho-secret"},
			Key:                  "api-key",
		},
	})
	env := BuildHonchoConsumerEnv(inst)
	byName := map[string]corev1.EnvVar{}
	for _, e := range env {
		byName[e.Name] = e
	}
	assert.Equal(t, "http://demo-honcho:8000", byName["HONCHO_BASE_URL"].Value)
	assert.NotNil(t, byName["HONCHO_API_KEY"].ValueFrom)
	assert.Equal(t, "honcho-secret", byName["HONCHO_API_KEY"].ValueFrom.SecretKeyRef.Name)
}

func TestBuildHonchoConsumerEnv_Disabled(t *testing.T) {
	inst := instWithHoncho(hermesv1.HonchoSpec{Enabled: Ptr(false)})
	assert.Empty(t, BuildHonchoConsumerEnv(inst))
}
