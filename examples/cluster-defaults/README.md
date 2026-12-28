# `HermesClusterDefaults`: cluster-wide defaults

The defaulting webhook fills `nil` fields on every `HermesInstance` from
the cluster-scoped singleton named `cluster`. Explicit values on the
instance always win: `HermesClusterDefaults` never overrides.

Use this to:

- Centralise the operator's image repository + tag for hermes-agent.
- Mandate IRSA / Workload Identity annotations on every ServiceAccount.
- Mandate a default StorageClass + size for the PVC.
- Mandate observability (`serviceMonitor.enabled=true`) and the NetworkPolicy
  (`security.networkPolicy.enabled=true`) without having to repeat them on
  every instance.

The CR name **must** be `cluster`. The validating webhook rejects any
other name.

## Apply

```bash
kubectl apply -f clusterdefaults.yaml
```

## Verify

```bash
kubectl get hcd cluster -o jsonpath='{.status.conditions[?(@.type=="Ready")]}'
# { "status":"True", "reason":"Singleton", ... }

# Apply a minimal HermesInstance that omits image, storage, networking:
# they will all be filled by the defaults.
kubectl create namespace agents
kubectl apply -n agents -f - <<'YAML'
apiVersion: hermes.agent/v1
kind: HermesInstance
metadata:
  name: defaulted
spec:
  config:
    raw:
      logging:
        level: info
YAML

kubectl get hi defaulted -n agents -o jsonpath='{.spec.image}'
# {"repository":"ghcr.io/stubbi/hermes-agent","tag":"v0.16.0", ...}
```

## What this defaults

| Spec path | Default |
|---|---|
| `spec.image.repository` | `ghcr.io/stubbi/hermes-agent` |
| `spec.image.tag` | `v0.16.0` |
| `spec.storage.persistence.storageClassName` | `gp3` |
| `spec.storage.persistence.size` | `10Gi` |
| `spec.security.rbac.annotations` | `{eks.amazonaws.com/role-arn: arn:aws:iam::...}` |
| `spec.observability.serviceMonitor.enabled` | `true` |
| `spec.security.networkPolicy.enabled` | `true` |

## Important: ordering

The defaulter runs once per admission, *before* the validator. Defaults
filled from `HermesClusterDefaults` are persisted to etcd as part of the
admitted object. Editing the singleton later does not retroactively
re-default existing objects: only new admissions pick up the new
defaults. This is intentional and matches how `LimitRange` works.

To force-resync, re-apply the affected instances with `kubectl replace`.

## Removing the singleton

```bash
kubectl delete hcd cluster
```

Existing `HermesInstance` resources are unaffected (their fields are
already filled). New ones must set `spec.image.tag` or `spec.image.digest`
themselves: there is no built-in default tag.
