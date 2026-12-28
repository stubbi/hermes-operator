package resources

import (
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
)

// The defaults of spec.profileStore.honcho.image in the CRD.
const (
	honchoDefaultRepository = "ghcr.io/plastic-labs/honcho"
	honchoDefaultTag        = "v3.9.0"
)

// HonchoDeploymentName, HonchoServiceName, HonchoPVCName return deterministic
// resource names. The PVC name is locked because Plan 4 Task 11 hard-codes
// `<inst>-honcho-data`.
func HonchoDeploymentName(inst *hermesv1.HermesInstance) string {
	return inst.Name + "-honcho"
}
func HonchoServiceName(inst *hermesv1.HermesInstance) string {
	return inst.Name + "-honcho"
}
func HonchoPVCName(inst *hermesv1.HermesInstance) string {
	return inst.Name + "-honcho-data"
}

// HonchoLabels returns labels for the Honcho sub-stack.
func HonchoLabels(inst *hermesv1.HermesInstance) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":       "honcho",
		"app.kubernetes.io/instance":   HonchoDeploymentName(inst),
		"app.kubernetes.io/managed-by": "hermes-operator",
		"app.kubernetes.io/part-of":    "hermes.agent",
		"hermes.agent/instance":        inst.Name,
	}
}

// honchoEnabled reports whether the user opted into Honcho.
func honchoEnabled(inst *hermesv1.HermesInstance) bool {
	return BoolValue(inst.Spec.ProfileStore.Honcho.Enabled)
}

// BuildHonchoPVC returns the Honcho data PVC (5Gi default).
func BuildHonchoPVC(inst *hermesv1.HermesInstance) *corev1.PersistentVolumeClaim {
	p := inst.Spec.ProfileStore.Honcho.Persistence
	size := p.Size
	if size == "" {
		size = "5Gi"
	}
	return &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name:      HonchoPVCName(inst),
			Namespace: inst.Namespace,
			Labels:    HonchoLabels(inst),
		},
		Spec: corev1.PersistentVolumeClaimSpec{
			AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(size)},
			},
			StorageClassName: p.StorageClassName,
		},
	}
}

// BuildHonchoService returns a ClusterIP Service.
func BuildHonchoService(inst *hermesv1.HermesInstance) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Name:      HonchoServiceName(inst),
			Namespace: inst.Namespace,
			Labels:    HonchoLabels(inst),
		},
		Spec: corev1.ServiceSpec{
			Type:            corev1.ServiceTypeClusterIP,
			SessionAffinity: corev1.ServiceAffinityNone,
			Selector: map[string]string{
				"app.kubernetes.io/name":     "honcho",
				"app.kubernetes.io/instance": HonchoDeploymentName(inst),
			},
			Ports: []corev1.ServicePort{{
				Name:       "http",
				Port:       8000,
				TargetPort: intstr.FromString("http"),
				Protocol:   corev1.ProtocolTCP,
			}},
		},
	}
}

// BuildHonchoDeployment returns the Honcho Deployment: the API and the worker in
// one pod, after an init container that prepares the database.
func BuildHonchoDeployment(inst *hermesv1.HermesInstance) *appsv1.Deployment {
	h := inst.Spec.ProfileStore.Honcho
	image := honchoImageRef(h)
	labels := HonchoLabels(inst)

	container := func(name string, command ...string) corev1.Container {
		return corev1.Container{
			Name:                     name,
			Image:                    image,
			ImagePullPolicy:          honchoPullPolicy(h),
			Command:                  command,
			TerminationMessagePath:   "/dev/termination-log",
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			Env:                      h.Env,
			EnvFrom:                  h.EnvFrom,
			Resources:                h.Resources,
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: Ptr(false),
				ReadOnlyRootFilesystem:   Ptr(true),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			VolumeMounts: []corev1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}},
		}
	}

	// The image starts the API only. Migrations have to run before it, and
	// without the worker Honcho stores messages but learns nothing from them.
	migrate := container("migrate", "python", "scripts/provision_db.py")
	worker := container("deriver", "python", "-m", "src.deriver")
	api := container("honcho")
	api.Ports = []corev1.ContainerPort{{
		Name: "http", ContainerPort: 8000, Protocol: corev1.ProtocolTCP,
	}}
	api.ReadinessProbe = &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/health",
				Port: intstr.FromString("http"),
			},
		},
		InitialDelaySeconds: 5,
		PeriodSeconds:       10,
		TimeoutSeconds:      2,
		FailureThreshold:    3,
		SuccessThreshold:    1,
	}
	api.LivenessProbe = &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString("http")},
		},
		InitialDelaySeconds: 30,
		PeriodSeconds:       30,
		TimeoutSeconds:      5,
		FailureThreshold:    3,
		SuccessThreshold:    1,
	}

	volumes := []corev1.Volume{
		{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}
	// Honcho itself keeps nothing here: the volume holds the snapshots of
	// addProfileSnapshot.
	if BoolValueOrDefault(h.Persistence.Enabled, true) {
		api.VolumeMounts = append(api.VolumeMounts, corev1.VolumeMount{Name: "honcho-data", MountPath: "/data"})
		volumes = append(volumes, corev1.Volume{Name: "honcho-data", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: HonchoPVCName(inst)},
		}})
	}

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      HonchoDeploymentName(inst),
			Namespace: inst.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas:                Ptr(int32(1)),
			RevisionHistoryLimit:    Ptr(int32(10)),
			ProgressDeadlineSeconds: Ptr(int32(600)),
			Strategy:                appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{
				"app.kubernetes.io/name":     "honcho",
				"app.kubernetes.io/instance": HonchoDeploymentName(inst),
			}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy:                 corev1.RestartPolicyAlways,
					DNSPolicy:                     corev1.DNSClusterFirst,
					SchedulerName:                 "default-scheduler",
					TerminationGracePeriodSeconds: Ptr(int64(30)),
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: Ptr(true),
						RunAsUser:    Ptr(int64(1000)),
						RunAsGroup:   Ptr(int64(1000)),
						FSGroup:      Ptr(int64(1000)),
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					InitContainers: []corev1.Container{migrate},
					Containers:     []corev1.Container{api, worker},
					Volumes:        volumes,
				},
			},
		},
	}
}

// BuildHonchoConsumerEnv returns env vars added to the hermes container.
func BuildHonchoConsumerEnv(inst *hermesv1.HermesInstance) []corev1.EnvVar {
	if !honchoEnabled(inst) {
		return nil
	}
	out := []corev1.EnvVar{
		{Name: "HONCHO_BASE_URL", Value: fmt.Sprintf("http://%s:8000", HonchoServiceName(inst))},
	}
	if ref := inst.Spec.ProfileStore.Honcho.APIKeySecretRef; ref != nil {
		out = append(out, corev1.EnvVar{
			Name: "HONCHO_API_KEY",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: ref.LocalObjectReference,
					Key:                  ref.Key,
				},
			},
		})
	}
	return out
}

func honchoImageRef(h hermesv1.HonchoSpec) string {
	repo := h.Image.Repository
	if repo == "" {
		repo = honchoDefaultRepository
	}
	tag := h.Image.Tag
	// 0.1.0 was the default of earlier CRDs, so stored instances have it. No such
	// image was ever published.
	if tag == "" || (tag == "0.1.0" && repo == honchoDefaultRepository) {
		tag = honchoDefaultTag
	}
	return fmt.Sprintf("%s:%s", repo, tag)
}

func honchoPullPolicy(h hermesv1.HonchoSpec) corev1.PullPolicy {
	if h.Image.PullPolicy == "" {
		return corev1.PullIfNotPresent
	}
	return corev1.PullPolicy(h.Image.PullPolicy)
}
