package webhook

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
	"github.com/paperclipinc/hermes-operator/internal/resources"
)

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require := hermesv1.AddToScheme(scheme)
	assert.NoError(t, require)
	assert.NoError(t, corev1.AddToScheme(scheme))
	return scheme
}

func TestDefaulter_FillsNilFromClusterDefaults(t *testing.T) {
	t.Parallel()
	scheme := newScheme(t)
	hcd := &hermesv1.HermesClusterDefaults{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: hermesv1.HermesClusterDefaultsSpec{
			Image: hermesv1.ImageSpec{
				Repository: "ghcr.io/stubbi/hermes-agent",
				Tag:        "1.4.2",
			},
			Storage: hermesv1.StorageSpec{
				Persistence: hermesv1.PersistenceSpec{Size: "10Gi"},
			},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hcd).Build()
	d := &HermesInstanceDefaulter{Client: c}

	inst := &hermesv1.HermesInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"},
	}
	assert.NoError(t, d.Default(context.Background(), inst))

	assert.Equal(t, "ghcr.io/stubbi/hermes-agent", inst.Spec.Image.Repository)
	assert.Equal(t, "1.4.2", inst.Spec.Image.Tag)
	assert.Equal(t, "10Gi", inst.Spec.Storage.Persistence.Size)
}

func TestDefaulter_ExplicitInstanceValuesAlwaysWin(t *testing.T) {
	t.Parallel()
	scheme := newScheme(t)
	hcd := &hermesv1.HermesClusterDefaults{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: hermesv1.HermesClusterDefaultsSpec{
			Image: hermesv1.ImageSpec{Repository: "default-repo", Tag: "default-tag"},
		},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(hcd).Build()
	d := &HermesInstanceDefaulter{Client: c}

	inst := &hermesv1.HermesInstance{
		ObjectMeta: metav1.ObjectMeta{Name: "demo"},
		Spec: hermesv1.HermesInstanceSpec{
			Image: hermesv1.ImageSpec{Repository: "explicit-repo", Tag: "explicit-tag"},
		},
	}
	assert.NoError(t, d.Default(context.Background(), inst))
	assert.Equal(t, "explicit-repo", inst.Spec.Image.Repository)
	assert.Equal(t, "explicit-tag", inst.Spec.Image.Tag)
}

func TestDefaulter_NoClusterDefaultsIsNotAnError(t *testing.T) {
	t.Parallel()
	scheme := newScheme(t)
	c := fake.NewClientBuilder().WithScheme(scheme).Build()
	d := &HermesInstanceDefaulter{Client: c}
	inst := &hermesv1.HermesInstance{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}
	err := d.Default(context.Background(), inst)
	assert.NoError(t, err, "missing HermesClusterDefaults is allowed")
	_ = apierrors.IsNotFound(nil)
}

// The operator's built-in resource floor (#124) has to be overridable for a
// whole cluster, not just per instance, so applyOperatorDefaults propagates
// from HermesClusterDefaults the same way requests and limits do.
func TestApplyClusterDefaults_ResourcesAndOptOut(t *testing.T) {
	t.Parallel()
	falseVal := false
	hcd := &hermesv1.HermesClusterDefaults{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: hermesv1.HermesClusterDefaultsSpec{
			Resources: hermesv1.ResourcesSpec{
				Requests:              corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("250m")},
				ApplyOperatorDefaults: &falseVal,
			},
		},
	}

	t.Run("fills an instance that says nothing", func(t *testing.T) {
		inst := &hermesv1.HermesInstance{ObjectMeta: metav1.ObjectMeta{Name: "demo"}}
		ApplyClusterDefaults(inst, hcd)
		assert.Equal(t, resource.MustParse("250m"), inst.Spec.Resources.Requests[corev1.ResourceCPU])
		if assert.NotNil(t, inst.Spec.Resources.ApplyOperatorDefaults) {
			assert.False(t, *inst.Spec.Resources.ApplyOperatorDefaults)
		}
	})

	t.Run("never overrides the instance", func(t *testing.T) {
		trueVal := true
		inst := &hermesv1.HermesInstance{
			ObjectMeta: metav1.ObjectMeta{Name: "demo"},
			Spec: hermesv1.HermesInstanceSpec{
				Resources: hermesv1.ResourcesSpec{
					Requests:              corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
					ApplyOperatorDefaults: &trueVal,
				},
			},
		}
		ApplyClusterDefaults(inst, hcd)
		assert.Equal(t, resource.MustParse("1"), inst.Spec.Resources.Requests[corev1.ResourceCPU])
		if assert.NotNil(t, inst.Spec.Resources.ApplyOperatorDefaults) {
			assert.True(t, *inst.Spec.Resources.ApplyOperatorDefaults)
		}
	})
}

// egressPolicy (#125) is cluster-defaultable: an unset instance value inherits
// from HermesClusterDefaults, an explicit one wins.
func TestApplyClusterDefaults_EgressPolicy(t *testing.T) {
	t.Parallel()
	hcd := &hermesv1.HermesClusterDefaults{}
	hcd.Spec.Security.NetworkPolicy.EgressPolicy = hermesv1.EgressPolicyAllowlist

	inherit := &hermesv1.HermesInstance{}
	ApplyClusterDefaults(inherit, hcd)
	assert.Equal(t, hermesv1.EgressPolicyAllowlist, inherit.Spec.Security.NetworkPolicy.EgressPolicy)

	explicit := &hermesv1.HermesInstance{}
	explicit.Spec.Security.NetworkPolicy.EgressPolicy = hermesv1.EgressPolicyOpen
	ApplyClusterDefaults(explicit, hcd)
	assert.Equal(t, hermesv1.EgressPolicyOpen, explicit.Spec.Security.NetworkPolicy.EgressPolicy)
}

func TestApplyClusterDefaults_NetworkPolicyPrecedence(t *testing.T) {
	t.Parallel()
	type policy = hermesv1.NetworkPolicyDefaults
	allowlist, open := hermesv1.EgressPolicyAllowlist, hermesv1.EgressPolicyOpen
	for name, tc := range map[string]struct {
		instance, security, networking, want policy
	}{
		"nothing set": {},
		"only networking": {
			networking: policy{Enabled: Ptr(false), AllowDNS: Ptr(false), EgressPolicy: allowlist},
			want:       policy{Enabled: Ptr(false), AllowDNS: Ptr(false), EgressPolicy: allowlist},
		},
		"security wins over networking": {
			security:   policy{Enabled: Ptr(true), AllowDNS: Ptr(true), EgressPolicy: open},
			networking: policy{Enabled: Ptr(false), AllowDNS: Ptr(false), EgressPolicy: allowlist},
			want:       policy{Enabled: Ptr(true), AllowDNS: Ptr(true), EgressPolicy: open},
		},
		"the instance wins over both": {
			instance:   policy{Enabled: Ptr(true), AllowDNS: Ptr(true), EgressPolicy: open},
			security:   policy{Enabled: Ptr(false), AllowDNS: Ptr(false), EgressPolicy: allowlist},
			networking: policy{Enabled: Ptr(false), AllowDNS: Ptr(false), EgressPolicy: allowlist},
			want:       policy{Enabled: Ptr(true), AllowDNS: Ptr(true), EgressPolicy: open},
		},
		"each field on its own": {
			instance:   policy{Enabled: Ptr(true)},
			security:   policy{Enabled: Ptr(false), AllowDNS: Ptr(true)},
			networking: policy{Enabled: Ptr(false), AllowDNS: Ptr(false), EgressPolicy: allowlist},
			want:       policy{Enabled: Ptr(true), AllowDNS: Ptr(true), EgressPolicy: allowlist},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			inst, hcd := &hermesv1.HermesInstance{}, &hermesv1.HermesClusterDefaults{}
			inst.Spec.Security.NetworkPolicy.Enabled = tc.instance.Enabled
			inst.Spec.Security.NetworkPolicy.AllowDNS = tc.instance.AllowDNS
			inst.Spec.Security.NetworkPolicy.EgressPolicy = tc.instance.EgressPolicy
			hcd.Spec.Security.NetworkPolicy, hcd.Spec.Networking.NetworkPolicy = tc.security, tc.networking
			ApplyClusterDefaults(inst, hcd)
			got := inst.Spec.Security.NetworkPolicy
			assert.Equal(t, tc.want, policy{Enabled: got.Enabled, AllowDNS: got.AllowDNS, EgressPolicy: got.EgressPolicy})
		})
	}
}

// Every value of an instance that sets one field in each block, with and without
// cluster defaults.
func TestDefaulter_FillsTheRestOfAPartialBlock(t *testing.T) {
	t.Parallel()
	partial := func() *hermesv1.HermesInstance {
		inst := &hermesv1.HermesInstance{}
		inst.Spec.Image.Tag = "v1"
		inst.Spec.Storage.Persistence.Enabled = Ptr(true)
		inst.Spec.Security.NetworkPolicy.AllowedEgressCIDRs = []string{"10.0.0.0/8"}
		inst.Spec.Networking.Service.Annotations = map[string]string{"a": "b"}
		inst.Spec.Observability.Metrics.Enabled = Ptr(true)
		inst.Spec.Observability.Logging.Level = "debug"
		return inst
	}
	cluster := &hermesv1.HermesClusterDefaults{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster"},
		Spec: hermesv1.HermesClusterDefaultsSpec{
			Image:      hermesv1.ImageSpec{Repository: "mirror.example.com/hermes-agent", PullPolicy: "Always"},
			Storage:    hermesv1.StorageSpec{Persistence: hermesv1.PersistenceSpec{Size: "10Gi"}},
			Security:   hermesv1.SecurityDefaults{NetworkPolicy: hermesv1.NetworkPolicyDefaults{Enabled: Ptr(false), AllowDNS: Ptr(false)}},
			Networking: hermesv1.NetworkingDefaults{Service: hermesv1.ServiceDefaults{Type: corev1.ServiceTypeNodePort}},
			Observability: hermesv1.ObservabilityDefaults{
				Metrics:        hermesv1.MetricsSpec{Port: 9191, Secure: Ptr(true)},
				ServiceMonitor: hermesv1.ServiceMonitorSpec{Enabled: Ptr(true)},
				PrometheusRule: hermesv1.PrometheusRuleSpec{Enabled: Ptr(true)},
				Logging:        hermesv1.LoggingSpec{Format: hermesv1.LogFormatJSON, Level: "error"},
			},
		},
	}
	builtIn := func(inst *hermesv1.HermesInstance) {
		inst.Spec.Image.Repository, inst.Spec.Image.PullPolicy = "ghcr.io/stubbi/hermes-agent", "IfNotPresent"
		inst.Spec.Storage.Persistence.Size = "1Gi"
		inst.Spec.Security.NetworkPolicy.Enabled, inst.Spec.Security.NetworkPolicy.AllowDNS = Ptr(true), Ptr(true)
		inst.Spec.Networking.Service.Type = corev1.ServiceTypeClusterIP
		inst.Spec.Observability.Metrics.Port, inst.Spec.Observability.Metrics.Secure = 9090, Ptr(false)
		inst.Spec.Observability.ServiceMonitor.Enabled = Ptr(false)
		inst.Spec.Observability.PrometheusRule.Enabled = Ptr(false)
		inst.Spec.Observability.Logging.Format = hermesv1.LogFormatText
	}
	for name, tc := range map[string]struct {
		defaults []client.Object
		instance func(*hermesv1.HermesInstance)
		want     func(*hermesv1.HermesInstance)
	}{
		"no cluster defaults": {want: builtIn},
		"cluster defaults": {
			defaults: []client.Object{cluster},
			want: func(inst *hermesv1.HermesInstance) {
				inst.Spec.Image.Repository, inst.Spec.Image.PullPolicy = "mirror.example.com/hermes-agent", "Always"
				inst.Spec.Storage.Persistence.Size = "10Gi"
				inst.Spec.Security.NetworkPolicy.Enabled, inst.Spec.Security.NetworkPolicy.AllowDNS = Ptr(false), Ptr(false)
				inst.Spec.Networking.Service.Type = corev1.ServiceTypeNodePort
				inst.Spec.Observability.Metrics.Port, inst.Spec.Observability.Metrics.Secure = 9191, Ptr(true)
				inst.Spec.Observability.ServiceMonitor.Enabled = Ptr(true)
				inst.Spec.Observability.PrometheusRule.Enabled = Ptr(true)
				inst.Spec.Observability.Logging.Format = hermesv1.LogFormatJSON
			},
		},
		// What instances from before the upgrade have stored.
		"explicit values that equal the built-in ones": {
			defaults: []client.Object{cluster},
			instance: builtIn,
			want:     builtIn,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := &HermesInstanceDefaulter{Client: fake.NewClientBuilder().WithScheme(newScheme(t)).WithObjects(tc.defaults...).Build()}
			got, want := partial(), partial()
			if tc.instance != nil {
				tc.instance(got)
			}
			tc.want(want)
			assert.NoError(t, d.Default(context.Background(), got))
			assert.Equal(t, want.Spec, got.Spec)
		})
	}
}

// An instance that is stored while the webhook is off has none of these values.
// It must get the same objects.
func TestBuiltInDefaults_AreWhatTheBuildersAssume(t *testing.T) {
	t.Parallel()
	stored := &hermesv1.HermesInstance{ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "agents"}}
	stored.Spec.Image.Tag = "v1"
	defaulted := stored.DeepCopy()
	ApplyClusterDefaults(defaulted, builtInDefaults())
	assert.NotEqual(t, stored.Spec, defaulted.Spec)

	assert.Equal(t, resources.BuildStatefulSet(defaulted, nil), resources.BuildStatefulSet(stored, nil))
	assert.Equal(t, resources.BuildPVC(defaulted), resources.BuildPVC(stored))
	assert.Equal(t, resources.BuildService(defaulted), resources.BuildService(stored))
	assert.Equal(t, resources.BuildNetworkPolicy(defaulted), resources.BuildNetworkPolicy(stored))
	assert.Equal(t, resources.BuildServiceMonitor(defaulted), resources.BuildServiceMonitor(stored))
}
