package webhook

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"

	hermesv1 "github.com/paperclipinc/hermes-operator/api/v1"
	"github.com/paperclipinc/hermes-operator/internal/resources"
)

// HermesInstanceDefaulter fills nil fields on a HermesInstance from the
// HermesClusterDefaults singleton (name "cluster"), and what is left from the
// built-in defaults. It never overrides explicit values.
type HermesInstanceDefaulter struct {
	client.Client
}

var _ admission.CustomDefaulter = &HermesInstanceDefaulter{}

// Default implements admission.CustomDefaulter.
func (d *HermesInstanceDefaulter) Default(ctx context.Context, obj runtime.Object) error {
	inst, ok := obj.(*hermesv1.HermesInstance)
	if !ok {
		return fmt.Errorf("expected *HermesInstance, got %T", obj)
	}
	hcd := &hermesv1.HermesClusterDefaults{}
	err := d.Get(ctx, types.NamespacedName{Name: "cluster"}, hcd)
	if client.IgnoreNotFound(err) != nil {
		return fmt.Errorf("get HermesClusterDefaults: %w", err)
	}
	ApplyClusterDefaults(inst, hcd)
	ApplyClusterDefaults(inst, builtInDefaults())
	return nil
}

// builtInDefaults returns the values of the fields that HermesClusterDefaults
// can set and does not. They must not be schema defaults of the CRD: the API
// server applies those before this webhook runs, and they would hide the cluster
// default in every block that the instance sets in part. The builders use the
// same values, for instances that are stored while the webhook is off.
func builtInDefaults() *hermesv1.HermesClusterDefaults {
	return &hermesv1.HermesClusterDefaults{Spec: hermesv1.HermesClusterDefaultsSpec{
		Image: hermesv1.ImageSpec{
			Repository: resources.DefaultAgentRepository,
			PullPolicy: string(corev1.PullIfNotPresent),
		},
		Storage: hermesv1.StorageSpec{Persistence: hermesv1.PersistenceSpec{Size: resources.DefaultVolumeSize}},
		Security: hermesv1.SecurityDefaults{
			NetworkPolicy: hermesv1.NetworkPolicyDefaults{Enabled: Ptr(true), AllowDNS: Ptr(true)},
		},
		Networking: hermesv1.NetworkingDefaults{Service: hermesv1.ServiceDefaults{Type: corev1.ServiceTypeClusterIP}},
		Observability: hermesv1.ObservabilityDefaults{
			Metrics:        hermesv1.MetricsSpec{Enabled: Ptr(true), Port: resources.DefaultMetricsPort, Secure: Ptr(false)},
			ServiceMonitor: hermesv1.ServiceMonitorSpec{Enabled: Ptr(false)},
			PrometheusRule: hermesv1.PrometheusRuleSpec{Enabled: Ptr(false)},
			Logging:        hermesv1.LoggingSpec{Format: hermesv1.LogFormatText, Level: "info"},
		},
	}}
}

// ApplyClusterDefaults mutates inst in place, filling nil fields from hcd.
func ApplyClusterDefaults(inst *hermesv1.HermesInstance, hcd *hermesv1.HermesClusterDefaults) {
	if inst.Spec.Image.Repository == "" {
		inst.Spec.Image.Repository = hcd.Spec.Image.Repository
	}
	if inst.Spec.Image.Tag == "" {
		inst.Spec.Image.Tag = hcd.Spec.Image.Tag
	}
	if inst.Spec.Image.PullPolicy == "" {
		inst.Spec.Image.PullPolicy = hcd.Spec.Image.PullPolicy
	}

	if inst.Spec.Storage.Persistence.Size == "" {
		inst.Spec.Storage.Persistence.Size = hcd.Spec.Storage.Persistence.Size
	}
	if inst.Spec.Storage.Persistence.StorageClassName == nil {
		inst.Spec.Storage.Persistence.StorageClassName = hcd.Spec.Storage.Persistence.StorageClassName
	}

	if inst.Spec.Resources.Requests == nil {
		inst.Spec.Resources.Requests = hcd.Spec.Resources.Requests
	}
	if inst.Spec.Resources.Limits == nil {
		inst.Spec.Resources.Limits = hcd.Spec.Resources.Limits
	}
	if inst.Spec.Resources.ApplyOperatorDefaults == nil {
		inst.Spec.Resources.ApplyOperatorDefaults = hcd.Spec.Resources.ApplyOperatorDefaults
	}

	if inst.Spec.Security.RBAC.Annotations == nil {
		inst.Spec.Security.RBAC.Annotations = hcd.Spec.Security.ServiceAccount.Annotations
	}
	// The cluster defaults have two places for the same fields. Each step fills
	// only what is still unset, so security wins over networking, field by field.
	for _, np := range []hermesv1.NetworkPolicyDefaults{hcd.Spec.Security.NetworkPolicy, hcd.Spec.Networking.NetworkPolicy} {
		if inst.Spec.Security.NetworkPolicy.Enabled == nil {
			inst.Spec.Security.NetworkPolicy.Enabled = np.Enabled
		}
		if inst.Spec.Security.NetworkPolicy.AllowDNS == nil {
			inst.Spec.Security.NetworkPolicy.AllowDNS = np.AllowDNS
		}
		if inst.Spec.Security.NetworkPolicy.EgressPolicy == "" {
			inst.Spec.Security.NetworkPolicy.EgressPolicy = np.EgressPolicy
		}
	}
	if own, ca := inst.Spec.Security.CABundle, hcd.Spec.Security.CABundle; own.ConfigMapName == "" && own.SecretName == "" &&
		(ca.ConfigMapName != "" || ca.SecretName != "") {
		inst.Spec.Security.CABundle = hcd.Spec.Security.CABundle
	}

	if inst.Spec.Networking.Service.Type == "" {
		inst.Spec.Networking.Service.Type = hcd.Spec.Networking.Service.Type
	}

	if inst.Spec.Observability.Metrics.Enabled == nil {
		inst.Spec.Observability.Metrics.Enabled = hcd.Spec.Observability.Metrics.Enabled
	}
	if inst.Spec.Observability.Metrics.Port == 0 {
		inst.Spec.Observability.Metrics.Port = hcd.Spec.Observability.Metrics.Port
	}
	if inst.Spec.Observability.Metrics.Secure == nil {
		inst.Spec.Observability.Metrics.Secure = hcd.Spec.Observability.Metrics.Secure
	}
	if inst.Spec.Observability.ServiceMonitor.Enabled == nil {
		inst.Spec.Observability.ServiceMonitor.Enabled = hcd.Spec.Observability.ServiceMonitor.Enabled
	}
	if inst.Spec.Observability.PrometheusRule.Enabled == nil {
		inst.Spec.Observability.PrometheusRule.Enabled = hcd.Spec.Observability.PrometheusRule.Enabled
	}
	if inst.Spec.Observability.Logging.Format == "" {
		inst.Spec.Observability.Logging.Format = hcd.Spec.Observability.Logging.Format
	}
	if inst.Spec.Observability.Logging.Level == "" {
		inst.Spec.Observability.Logging.Level = hcd.Spec.Observability.Logging.Level
	}
}
