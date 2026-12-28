package webhook

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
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

// spec.registry.pullSecretName is cluster-defaultable: an instance that leaves
// spec.image.imagePullSecrets nil inherits a single entry from the singleton,
// an explicit list wins, and an explicit empty list opts out.
func TestApplyClusterDefaults_PullSecretName(t *testing.T) {
	t.Parallel()
	hcd := &hermesv1.HermesClusterDefaults{}
	hcd.Spec.Registry.PullSecretName = "ghcr-pull"

	inherit := &hermesv1.HermesInstance{}
	ApplyClusterDefaults(inherit, hcd)
	assert.Equal(t, []corev1.LocalObjectReference{{Name: "ghcr-pull"}}, inherit.Spec.Image.ImagePullSecrets)

	explicit := &hermesv1.HermesInstance{}
	explicit.Spec.Image.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "own-pull"}}
	ApplyClusterDefaults(explicit, hcd)
	assert.Equal(t, []corev1.LocalObjectReference{{Name: "own-pull"}}, explicit.Spec.Image.ImagePullSecrets,
		"an explicit instance list wins over the cluster default")

	optOut := &hermesv1.HermesInstance{}
	optOut.Spec.Image.ImagePullSecrets = []corev1.LocalObjectReference{}
	ApplyClusterDefaults(optOut, hcd)
	assert.Empty(t, optOut.Spec.Image.ImagePullSecrets,
		"an explicit empty list opts out of the cluster default")
	assert.NotNil(t, optOut.Spec.Image.ImagePullSecrets, "opt-out stays explicit after defaulting")

	noDefault := &hermesv1.HermesInstance{}
	ApplyClusterDefaults(noDefault, &hermesv1.HermesClusterDefaults{})
	assert.Nil(t, noDefault.Spec.Image.ImagePullSecrets, "no cluster default leaves the field nil")
}


// The typed client sends an explicit empty list as [], but omitempty dropped
// it, so the webhook decoded nil and applied the cluster default. The opt-out
// must survive a JSON round trip; a missing field still means nil.
func TestApplyClusterDefaults_PullSecretOptOutSurvivesJSONRoundTrip(t *testing.T) {
	t.Parallel()
	hcd := &hermesv1.HermesClusterDefaults{}
	hcd.Spec.Registry.PullSecretName = "ghcr-pull"

	optOut := &hermesv1.HermesInstance{}
	optOut.Spec.Image.ImagePullSecrets = []corev1.LocalObjectReference{}
	raw, err := json.Marshal(optOut)
	assert.NoError(t, err)
	assert.Contains(t, string(raw), `"imagePullSecrets":[]`, "an explicit empty list stays on the wire")
	var fromWire hermesv1.HermesInstance
	assert.NoError(t, json.Unmarshal(raw, &fromWire))
	assert.NotNil(t, fromWire.Spec.Image.ImagePullSecrets, "an explicit empty list stays non-nil after decoding")
	ApplyClusterDefaults(&fromWire, hcd)
	assert.Empty(t, fromWire.Spec.Image.ImagePullSecrets, "the decoded opt-out wins over the cluster default")
	assert.NotNil(t, fromWire.Spec.Image.ImagePullSecrets, "the opt-out stays explicit after defaulting")

	inherit := &hermesv1.HermesInstance{}
	raw, err = json.Marshal(inherit)
	assert.NoError(t, err)
	assert.NotContains(t, string(raw), `"imagePullSecrets"`, "nil stays absent on the wire")
	var fromNil hermesv1.HermesInstance
	assert.NoError(t, json.Unmarshal(raw, &fromNil))
	assert.Nil(t, fromNil.Spec.Image.ImagePullSecrets)
	ApplyClusterDefaults(&fromNil, hcd)
	assert.Equal(t, []corev1.LocalObjectReference{{Name: "ghcr-pull"}}, fromNil.Spec.Image.ImagePullSecrets)
}
