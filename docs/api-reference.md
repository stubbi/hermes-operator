# API Reference

> **Source of truth:** Go types in `api/v1/`. This document is the human-readable summary; the CRD YAMLs under `config/crd/bases/` and the chart's `templates/crds/` are the machine truth.

## Table of Contents

- [HermesInstance](#hermesinstance)
  - [spec.image](#specimage)
  - [spec.config](#specconfig)
  - [spec.workspace](#specworkspace)
  - [spec.resources](#specresources)
  - [spec.security](#specsecurity)
  - [spec.storage](#specstorage)
  - [spec.networking](#specnetworking)
  - [spec.observability](#specobservability)
  - [spec.availability](#specavailability)
  - [spec.probes](#specprobes)
  - [spec.scheduling](#specscheduling)
  - [spec.selfConfigure](#specSelfconfigure)
  - [spec.initContainers, spec.sidecars, spec.extraVolumes, spec.extraVolumeMounts](#specextras)
  - [spec.env, spec.envFrom, spec.skills](#specenv)
  - [spec.suspended](#specsuspended)
  - [status](#hermesinstance-status)
- [HermesClusterDefaults](#hermesclusterdefaults)
  - [spec.image](#hcd-specimage)
  - [spec.registry](#hcd-specregistry)
  - [spec.storage](#hcd-specstorage)
  - [spec.security](#hcd-specsecurity)
  - [spec.observability](#hcd-specobservability)
  - [spec.networking](#hcd-specnetworking)
  - [spec.resources](#hcd-specresources)
  - [status](#hermesclusterdefaults-status)
- [HermesSelfConfig](#hermesselfconfig)

---

## HermesInstance

**API group / version:** `hermes.agent/v1`
**Kind:** `HermesInstance`
**Scope:** Namespaced
**Short names:** `hi`, `hermes`
**Categories:** `hermes`, `agents`

HermesInstance describes a single hermes-agent deployment backed by a StatefulSet and a PVC. The controller reconciles all subsystems (ConfigMap, Service, StatefulSet, NetworkPolicy, RBAC, PDB, HPA, Ingress, HTTPRoute, ServiceMonitor, PrometheusRule) and reports readiness via `.status.conditions`.

### spec.image

Selects the OCI image for the hermes-agent container.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.image.repository` | `string` | `ghcr.io/stubbi/hermes-agent` | Container image repository. |
| `spec.image.tag` | `string` | `latest` | Image tag. |
| `spec.image.pullPolicy` | `string` (enum) | `IfNotPresent` | Image pull policy. Allowed values: `Always`, `IfNotPresent`, `Never`. |

### spec.config

Supplies the body of `~/.hermes/config.yaml`. Exactly one of `raw` or `configMapRef` should be set; the validating webhook rejects both being unset and emits a warning when both are set with `mergeMode` unset.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.config.raw` | `RawConfig` (inline YAML, `runtime.RawExtension`) | `nil` | Inline YAML body of `config.yaml`. Users may write structured YAML directly in the manifest without escaping. |
| `spec.config.configMapRef` | `LocalObjectReference` | `nil` | References a ConfigMap in the same namespace whose `config.yaml` key holds the body. |
| `spec.config.mergeMode` | `string` (enum) | `replace` | Controls combination when both `raw` and `configMapRef` are set. `replace`: `raw` replaces the ConfigMap content entirely. `merge`: deep YAML merge; `raw` wins on key conflicts. |

### spec.workspace

Seeds initial files and directories into `~/.hermes` on first start. Nested paths are supported (e.g. `notes/finance/2026.md`); the workspace ConfigMap encodes nested paths using `__` as separator, which the runtime-init container (Plan 3) decodes back to filesystem paths.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.workspace.initialFiles` | `[]WorkspaceFile` (listType=map, listMapKey=path) | `[]` | Files to seed. Each entry has a `path` (relative to `~/.hermes`, 1-4096 chars, no leading/trailing slash) and a `content` (UTF-8 body, max 1 MiB). |
| `spec.workspace.initialDirs` | `[]string` (listType=set) | `[]` | Directories to `mkdir -p` on first start. |
| `spec.workspace.configMapRef` | `LocalObjectReference` | `nil` | User-owned ConfigMap whose entries are merged onto `initialFiles`. Operator-managed entries win on key conflicts. |
| `spec.workspace.bootstrap.enabled` | `*bool` | `false` | When true, hermes-agent runs a one-shot bootstrap script (`hermes onboard`) on first start. Plan 3 wires the actual init-container. |

**WorkspaceFile fields:**

| Field | Type | Constraints | Description |
|---|---|---|---|
| `path` | `string` | Required; 1-4096 chars; pattern `^[^/].*[^/]$\|^[^/]$` | Relative path under `~/.hermes`. |
| `content` | `string` | Max 1 MiB (1 048 576 chars) | UTF-8 body of the file. |

### spec.resources

Sets CPU/memory requests and limits on the agent container.

Resolution order, highest first: this block, then `HermesClusterDefaults.spec.resources` (folded in by the defaulting webhook), then the operator's built-in floor. Requests and limits resolve independently, so a spec that sets only one side keeps it verbatim and picks up the built-in for the other. A block you set is used as written, never key-merged.

The built-in floor is:

```yaml
requests:
  cpu: 500m
  memory: 512Mi
limits:
  cpu: "2"
  memory: 4Gi
```

It exists because an agent container executing model-driven code should not run unbounded: it can starve its node, and a `resources: {}` pod is BestEffort, the kubelet's first eviction candidate. The limits are generous because the shipped agent image bundles a browser stack (Playwright/Chromium) whose working set dwarfs the idle agent.

Set `applyOperatorDefaults: false` to keep the unset side genuinely unbounded, for instance where a known working set exceeds the limits above. Namespace-level `LimitRange` defaults only apply to a side left unbounded that way.

This floor arrived in 0.2.0 and changes the rendered pod for instances that previously left `spec.resources` unset. See [Upgrade Notes](upgrade-notes.md#020).

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.resources.requests` | `corev1.ResourceList` | operator floor above | Resource requests map (e.g. `cpu: 100m`, `memory: 128Mi`). |
| `spec.resources.limits` | `corev1.ResourceList` | operator floor above | Resource limits map (e.g. `cpu: 500m`, `memory: 512Mi`). |
| `spec.resources.applyOperatorDefaults` | `*bool` | `nil` (treated as `true`) | Set `false` to skip the built-in floor for whichever side is unset. |

### spec.security

Bundles pod/container security contexts, per-instance RBAC, NetworkPolicy, and optional CA-bundle injection.

#### spec.security.podSecurityContext

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.security.podSecurityContext` | `*corev1.PodSecurityContext` | `nil` (operator default applied) | Replaces (does not merge with) the operator's default pod security context. Operator default when nil: `fsGroup=1000`, `seccompProfile=RuntimeDefault`; `runAsNonRoot`/`runAsUser` are not set because the s6 `/init` must start as root. See [Pod security posture](security/pod-security.md). |

#### spec.security.containerSecurityContext

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.security.containerSecurityContext` | `*corev1.SecurityContext` | `nil` (operator default applied) | Replaces (does not merge with) the operator's default container security context. Operator default when nil: `allowPrivilegeEscalation=false`; the root filesystem stays writable and the runtime default capabilities are kept for the s6 uid remap. See [Pod security posture](security/pod-security.md). |

#### spec.security.rbac

Controls per-instance ServiceAccount, Role, and RoleBinding creation.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.security.rbac.createServiceAccount` | `*bool` | `true` | When true, the operator creates and owns a ServiceAccount named after the instance. Set to false to supply your own. |
| `spec.security.rbac.serviceAccountName` | `string` | `""` | Used when `createServiceAccount=false`. Name of an externally-managed ServiceAccount in the same namespace. |
| `spec.security.rbac.annotations` | `map[string]string` | `nil` | Annotations applied to the operator-created ServiceAccount. Use for IRSA (`eks.amazonaws.com/role-arn`), GKE Workload Identity (`iam.gke.io/gcp-service-account`), Azure Workload Identity, etc. |

#### spec.security.networkPolicy

Controls per-instance NetworkPolicy creation (default-deny baseline + selective allow).

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.security.networkPolicy.enabled` | `*bool` | `true` | When true, the operator creates a deny-all NetworkPolicy plus selective allow rules: DNS egress, port-443 egress (unless `egressPolicy: Allowlist`), and Service ingress from the same namespace. |
| `spec.security.networkPolicy.allowDNS` | `*bool` | `true` | Emits a standard DNS egress rule (UDP+TCP port 53 to any peer). Disable only when CoreDNS is reachable via a different transport (e.g. node-local DNS via hostNetwork). |
| `spec.security.networkPolicy.egressPolicy` | `string` (enum) | `""` (behaves as `Open`; inherits from HermesClusterDefaults) | `Open` keeps the TCP/443 any-destination egress baseline. `Allowlist` drops it (and the per-gateway any-destination TCP/443 rule), leaving only DNS, `allowedEgressCIDRs`, `additionalEgress` and in-cluster sibling rules; model APIs, gateway platforms and the Tailscale control plane must then be allowed explicitly. See [conventions](conventions.md#well-known-egress-endpoints). |
| `spec.security.networkPolicy.allowedIngressNamespaces` | `[]string` (listType=set) | `[]` | Additional namespaces whose pods may connect to the agent's exposed ports (beyond the instance's own namespace). |
| `spec.security.networkPolicy.allowedIngressCIDRs` | `[]string` (listType=set) | `[]` | CIDRs that may connect to the agent's exposed ports. |
| `spec.security.networkPolicy.allowedEgressCIDRs` | `[]string` (listType=set) | `[]` | CIDRs the agent may connect to in addition to operator-built defaults (DNS, plus port 443 under `egressPolicy: Open`). |
| `spec.security.networkPolicy.additionalEgress` | `[]networkingv1.NetworkPolicyEgressRule` | `[]` | User-supplied egress rules appended verbatim to the generated NetworkPolicy. |

#### spec.security.caBundle

Optionally mounts a CA bundle into the agent container at `/etc/ssl/certs/hermes-ca-bundle.crt` and sets `SSL_CERT_FILE` in the agent environment. Exactly one of `configMapName` or `secretName` should be set.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.security.caBundle.configMapName` | `string` | `""` | References a ConfigMap in the same namespace holding the PEM bundle. |
| `spec.security.caBundle.secretName` | `string` | `""` | References a Secret in the same namespace holding the PEM bundle. |
| `spec.security.caBundle.key` | `string` | `ca.crt` | Data-map key holding the PEM bundle within the ConfigMap or Secret. |

### spec.storage

Controls the PVC backing `~/.hermes` for this instance.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.storage.persistence.enabled` | `*bool` | `true` | When true, the operator creates and manages a PVC for the agent's data directory. |
| `spec.storage.persistence.size` | `string` | `1Gi` | Requested PVC size (Kubernetes quantity string). |
| `spec.storage.persistence.storageClassName` | `*string` | `nil` (cluster default) | StorageClass name. When nil, the cluster's default StorageClass is used. |

Note: PVCs are immutable once created: the operator only creates, never updates them.

### spec.networking

Exposes the agent via a Service and optionally an Ingress.

#### spec.networking.service

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.networking.service.type` | `string` (enum) | `ClusterIP` | Service type. Allowed: `ClusterIP`, `NodePort`, `LoadBalancer`. |
| `spec.networking.service.clusterIP` | `string` | `""` (api-server allocates) | Set to `None` for a headless Service. |
| `spec.networking.service.ports` | `[]NamedServicePort` (listType=map, listMapKey=name) | `[]` (operator emits default `gateway` port on 8443) | List of Service ports. When empty, the operator emits a `gateway` port on 8443 matching the StatefulSet's container port. |
| `spec.networking.service.annotations` | `map[string]string` | `nil` | Annotations applied verbatim to the Service (LoadBalancer hints, etc.). |
| `spec.networking.service.loadBalancerClass` | `*string` | `nil` | Propagated when `type=LoadBalancer`. |
| `spec.networking.service.externalTrafficPolicy` | `string` (enum) | `""` | Propagated when `type=LoadBalancer` or `NodePort`. Allowed: `Cluster`, `Local`. |

**NamedServicePort fields:**

| Field | Type | Default | Description |
|---|---|---|---|
| `name` | `string` | Required | Port name (1-63 chars). |
| `port` | `int32` | Required | Service port number (1-65535). |
| `targetPort` | `*int32` | `nil` (defaults to `port`) | Container port to forward to. |
| `protocol` | `string` (enum) | `TCP` | Transport protocol. Allowed: `TCP`, `UDP`, `SCTP`. |
| `nodePort` | `int32` | `0` (api-server allocates) | Node port number. Honored only when Service type is `NodePort` or `LoadBalancer`. |

#### spec.networking.ingress

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.networking.ingress.enabled` | `*bool` | `false` | When true, the operator creates an Ingress for the agent. |
| `spec.networking.ingress.host` | `string` | `""` | Primary hostname for the Ingress rule. |
| `spec.networking.ingress.className` | `*string` | `nil` | IngressClass name (e.g. `nginx`, `traefik`). |
| `spec.networking.ingress.tls` | `[]IngressTLSSpec` | `[]` | TLS settings. Each entry has a required `secretName` and an optional `hosts` list (listType=set). |
| `spec.networking.ingress.annotations` | `map[string]string` | `nil` | Annotations applied to the Ingress. The operator merges provider-specific defaults (force-HTTPS, etc.) on top. |
| `spec.networking.ingress.pathType` | `string` (enum) | `Prefix` | Path type. Allowed: `Exact`, `Prefix`, `ImplementationSpecific`. |
| `spec.networking.ingress.path` | `string` | `/` | URL path for the Ingress rule. |
| `spec.networking.ingress.servicePortName` | `string` | `gateway` | Name of the Service port the Ingress routes to. |

#### spec.networking.httpRoute

Optional Gateway API HTTPRoute, an alternative to the Ingress for clusters that
run a Gateway API implementation. The operator emits an unstructured
`gateway.networking.k8s.io/v1` HTTPRoute (no extra controller dependency); the
Gateway API CRDs must be installed for the route to take effect. The route
mirrors the Ingress shape: a single prefix rule routing to the agent Service.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.networking.httpRoute.enabled` | `*bool` | `false` | When true, the operator creates an HTTPRoute for the agent. |
| `spec.networking.httpRoute.parentRefs` | `[]HTTPRouteParentRef` | `[]` | Gateways (or other parents) the route attaches to. Each entry has a required `name` and optional `namespace` and `sectionName`. |
| `spec.networking.httpRoute.hostnames` | `[]string` (listType=set) | `[]` | Hostnames matched by the route. |
| `spec.networking.httpRoute.path` | `string` | `/` | Path prefix routed to the agent Service. |
| `spec.networking.httpRoute.servicePortName` | `string` | `gateway` | Name of the Service port the route targets; resolved to the Service port number. |
| `spec.networking.httpRoute.annotations` | `map[string]string` | `nil` | Annotations applied verbatim to the HTTPRoute. |

### spec.observability

Controls metrics exposure, Prometheus Operator integration, and logging configuration.

#### spec.observability.metrics

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.observability.metrics.enabled` | `*bool` | `true` | When true, the agent container exposes a `/metrics` endpoint. |
| `spec.observability.metrics.port` | `int32` | `9090` | Port for the `/metrics` endpoint (1-65535). |
| `spec.observability.metrics.secure` | `*bool` | `false` | When true, `/metrics` requires bearer-token auth and uses HTTPS. The ServiceMonitor scheme/scrape settings must agree (see lesson #435/#440). |

#### spec.observability.serviceMonitor

Controls Prometheus Operator `ServiceMonitor` emission. When enabled, the operator emits an unstructured `ServiceMonitor`; the Prometheus Operator CRDs do not need to be present at compile time.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.observability.serviceMonitor.enabled` | `*bool` | `false` | When true, the operator creates a ServiceMonitor in the same namespace. |
| `spec.observability.serviceMonitor.labels` | `map[string]string` | `nil` | Extra labels on the ServiceMonitor for Prometheus label-selector matching (e.g. `release: kube-prometheus-stack`). |
| `spec.observability.serviceMonitor.interval` | `string` | `30s` | Scrape interval. Must match the Prometheus duration regex (e.g. `30s`, `1m`). |
| `spec.observability.serviceMonitor.scrapeTimeout` | `string` | `10s` | Scrape timeout. Must be less than or equal to `interval`. Must match the Prometheus duration regex. |

#### spec.observability.prometheusRule

Controls emission of a default `PrometheusRule` with hermes-agent alerts (HighRestartRate, MetricsDown, etc.).

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.observability.prometheusRule.enabled` | `*bool` | `false` | When true, the operator creates a PrometheusRule with default hermes-agent alerting rules. |
| `spec.observability.prometheusRule.additionalRules` | `[]PrometheusRule` | `[]` | User-supplied alert rules merged onto the operator default ruleset. Each entry has required `alert` (name) and `expr` (PromQL) fields, plus optional `for`, `labels`, and `annotations`. |

#### spec.observability.logging

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.observability.logging.format` | `string` (enum) | `text` | Agent log output format. Allowed: `text`, `json`. |
| `spec.observability.logging.level` | `string` (enum) | `info` | Agent log level. Allowed: `trace`, `debug`, `info`, `warn`, `error`. Plan 3 wires `HERMES_LOG_LEVEL` on the agent container. |

### spec.availability

Bundles PodDisruptionBudget, HorizontalPodAutoscaler, topology-spread constraints, and the pod termination grace period.

#### spec.availability.podDisruptionBudget

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.availability.podDisruptionBudget.enabled` | `*bool` | `false` | When true, the operator creates a PodDisruptionBudget. |
| `spec.availability.podDisruptionBudget.minAvailable` | `*IntOrString` | `nil` | Minimum available pods. Mutually exclusive with `maxUnavailable`. |
| `spec.availability.podDisruptionBudget.maxUnavailable` | `*IntOrString` | `nil` (defaults to `1` when neither is set and PDB is enabled) | Maximum unavailable pods. Mutually exclusive with `minAvailable`. |

#### spec.availability.horizontalPodAutoscaler

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.availability.horizontalPodAutoscaler.enabled` | `*bool` | `false` | When true, the operator creates a HorizontalPodAutoscaler. |
| `spec.availability.horizontalPodAutoscaler.minReplicas` | `*int32` | `1` | Minimum replica count (minimum value: 1). |
| `spec.availability.horizontalPodAutoscaler.maxReplicas` | `*int32` | `5` | Maximum replica count (minimum value: 1). |
| `spec.availability.horizontalPodAutoscaler.targetCPUUtilization` | `*int32` | `80` | Target CPU utilization percentage (1-100). The HPA metric target type is set explicitly to `Utilization`. |
| `spec.availability.horizontalPodAutoscaler.targetMemoryUtilization` | `*int32` | `nil` (disabled) | Target memory utilization percentage (1-100). When set, adds a memory-based HPA metric alongside the CPU metric. |
| `spec.availability.horizontalPodAutoscaler.behavior` | `*autoscalingv2.HorizontalPodAutoscalerBehavior` | `nil` | Forwarded verbatim to the HPA `spec.behavior` field for fine-grained scale-up/scale-down control. |

#### spec.availability.topologySpreadConstraints

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.availability.topologySpreadConstraints` | `[]corev1.TopologySpreadConstraint` | `[]` | List of topology-spread constraints applied to the agent pod. Forwarded verbatim to the StatefulSet pod template. |

#### spec.availability.terminationGracePeriodSeconds

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.availability.terminationGracePeriodSeconds` | `*int64` | `nil` (rendered as `30`) | Seconds the kubelet waits between SIGTERM and SIGKILL when the agent pod is deleted (rollout, drain, eviction, manual delete). Minimum `0`. An explicit value is used as written. Independent of `spec.probes.*.terminationGracePeriodSeconds`, which only applies to restarts triggered by that probe. Changing it changes the pod template, so it rolls the pod once. |

The agent image runs under s6-overlay, which has its own, shorter limit: about 3 seconds after SIGTERM it kills whatever is still running, however long the pod grace is. To let an in-flight run finish, raise both, and keep `S6_KILL_GRACETIME` (milliseconds) a few seconds below the pod grace:

```yaml
spec:
  availability:
    terminationGracePeriodSeconds: 120
  env:
    - name: S6_KILL_GRACETIME
      value: "110000"
```

The agent waits up to `agent.restart_drain_timeout` (180 seconds by default in v0.16.0) for running work. Set it in `spec.config.raw` below `S6_KILL_GRACETIME` if you want the agent to interrupt and save long runs itself. A pod can use the whole window on every rollout, so pick a value you can wait for.

### spec.probes

Overrides the operator's built-in liveness, readiness, and startup probes. Each field is a complete `corev1.Probe` applied verbatim: set every value you want non-default.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.probes.liveness` | `*corev1.Probe` | `nil` (operator default applied) | Replaces the operator's default liveness probe. |
| `spec.probes.readiness` | `*corev1.Probe` | `nil` (operator default applied) | Replaces the operator's default readiness probe. |
| `spec.probes.startup` | `*corev1.Probe` | `nil` (operator default applied) | Replaces the operator's default startup probe. |

### spec.scheduling

Targets the agent pod at specific nodes.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.scheduling.nodeSelector` | `map[string]string` | `nil` | Node labels that the pod must match (forwarded to `pod.spec.nodeSelector`). |
| `spec.scheduling.tolerations` | `[]corev1.Toleration` | `[]` | Tolerations applied to the pod (forwarded to `pod.spec.tolerations`). |
| `spec.scheduling.affinity` | `*corev1.Affinity` | `nil` | Node/pod affinity and anti-affinity rules (forwarded to `pod.spec.affinity`). |
| `spec.scheduling.priorityClassName` | `string` | `""` | PriorityClass name applied to the pod (forwarded to `pod.spec.priorityClassName`). |

### spec.selfConfigure

The allowlist policy for `HermesSelfConfig` mutations (Plan 4). Declares here so Plan 4 can target it via SSA without a CRD schema change. The validating webhook rejects `enabled=true` with `protectedKeys` empty.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.selfConfigure.enabled` | `*bool` | `nil` (Plan 4 interprets nil as false) | Whether agent self-mutation via HermesSelfConfig is permitted. Explicit `*bool` so the defaulter can distinguish "user said false" from "user did not set it". |
| `spec.selfConfigure.allowedActions` | `[]string` (listType=set) | `[]` | Permitted action categories Plan 4 enforces. Known values: `skills`, `config`, `envVars`, `workspaceFiles`, `profiles`. |
| `spec.selfConfigure.protectedKeys` | `[]string` (listType=set) | `[]` | Glob expressions over JSON paths that HermesSelfConfig may not mutate. Required to be non-empty when `enabled=true`. |

### spec extras

#### spec.initContainers

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.initContainers` | `[]corev1.Container` | `[]` | User-supplied init containers appended after any operator-managed init containers (e.g. the runtime-init container from Plan 3). |

#### spec.sidecars

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.sidecars` | `[]corev1.Container` | `[]` | User-supplied sidecar containers appended after operator-managed sidecars (e.g. ollama, web-terminal, tailscale from Plan 3). |

#### spec.extraVolumes

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.extraVolumes` | `[]corev1.Volume` | `[]` | Additional pod volumes appended to the operator-managed volume list. |

#### spec.extraVolumeMounts

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.extraVolumeMounts` | `[]corev1.VolumeMount` | `[]` | Additional volume mounts applied to the agent container, appended to the operator-managed list. |

### spec.env

#### spec.envFrom

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.envFrom` | `[]corev1.EnvFromSource` | `[]` | EnvFrom sources (ConfigMap or Secret refs) injected into the agent container. |

#### spec.env

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.env` | `[]corev1.EnvVar` (listType=map, listMapKey=name) | `[]` | Explicit environment variables for the agent container. The list-map key is `name` so HermesSelfConfig (Plan 4) can merge individual entries without replacing the whole list. |

#### spec.skills

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.skills` | `[]InstanceSkill` (listType=map, listMapKey=source) | `[]` | Declarative list of uv-installable skill sources. Each entry has a required `source` field (uv/pip-compatible install source, min length 1). Plan 3 wires the runtime; declared here so Plan 4's SSA can target it without a CRD schema change. |

### spec.suspended

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.suspended` | `bool` | `false` | When true, scales the StatefulSet to zero replicas. State (PVC, ConfigMap, etc.) is preserved. The instance `status.phase` transitions to `Suspended`. |

### `spec.runtime`

Controls the Python/uv runtime concerns of the agent container.

| Field | Type | Default | Description |
|---|---|---|---|
| `python` | string | `"3.11"` | Informational. The agent image's Python version is fixed at build time. |
| `uv.enabled` | *bool | `true` | When true, an init container runs `uv sync --frozen` against the lockfile bundled in the agent image. |
| `uv.extraIndexURL` | string | `""` | Appended to uv's index list. Useful for private PyPI mirrors. |
| `uv.cacheVolume.emptyDir` | EmptyDirVolumeSource | `{sizeLimit: 1Gi}` | Volume backing `/home/hermes/.cache/uv`. |
| `uv.cacheVolume.persistentVolumeClaim` | PersistentVolumeClaimVolumeSource | nil | If set, overrides the emptyDir. |
| `ffmpeg.enabled` | *bool | `true` | Toggles the FFmpeg dependency check (image always ships FFmpeg). |
| `ripgrep.enabled` | *bool | `true` | Toggles the ripgrep dependency check. |
| `extraAptPackages` | []string | `[]` | Adds APT packages via a root-privileged init container. **Security implication**: the init container runs as UID 0 for the duration of the apt install only. |
| `extraPipPackages` | []string | `[]` | Adds Python packages via `uv pip install` into a persistent venv on the data PVC (`/home/hermes/.hermes/.venv-extras`). |

### `spec.gateways`

Multi-platform messaging gateway bindings. Every platform is opt-in; tokens are referenced via Secret selectors so they can be rotated independently.

#### `spec.gateways.telegram`

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | *bool | `false` | Toggle. Enabling requires `botTokenSecretRef`. |
| `botTokenSecretRef` | SecretKeySelector | nil | Bot API token. Surfaced as `TELEGRAM_BOT_TOKEN`. |
| `allowedUserIDs` | []int64 | `[]` | Allow-list of Telegram user IDs. Surfaced as `TELEGRAM_ALLOWED_USERS` (comma-separated). The agent refuses everyone who is not listed or paired. |
| `webhookURL` | string | `""` | Public HTTPS URL to register with Telegram. Empty = long-poll. |

#### `spec.gateways.discord`

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | *bool | `false` | Toggle. Enabling requires `botTokenSecretRef`. |
| `botTokenSecretRef` | SecretKeySelector | nil | Bot token. Surfaced as `DISCORD_BOT_TOKEN`. |
| `applicationID` | string | `""` | Application snowflake. Surfaced as `DISCORD_APPLICATION_ID`. |
| `guildIDs` | []string | `[]` | Scopes slash-command registration. Surfaced as `DISCORD_GUILD_IDS` (comma-separated). |

#### `spec.gateways.slack`

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | *bool | `false` | Toggle. Enabling requires `botTokenSecretRef`. |
| `botTokenSecretRef` | SecretKeySelector | nil | `xoxb-` bot token. Surfaced as `SLACK_BOT_TOKEN`. |
| `appTokenSecretRef` | SecretKeySelector | nil | `xapp-` app-level token for Socket Mode. Surfaced as `SLACK_APP_TOKEN`. |
| `signingSecretRef` | SecretKeySelector | nil | Slack signing secret. Surfaced as `SLACK_SIGNING_SECRET`. |

#### `spec.gateways.whatsapp`

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | *bool | `false` | Toggle. Enabling requires `providerSecretRef`. |
| `providerSecretRef` | SecretKeySelector | nil | Provider credentials. The whole Secret is mounted as env with prefix `WHATSAPP_`, so for the Meta Cloud API name the keys `CLOUD_ACCESS_TOKEN` and `CLOUD_PHONE_NUMBER_ID`. |

#### `spec.gateways.signal`

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | *bool | `false` | Toggle. Enabling requires both `phoneNumberSecretRef` and `authTokenSecretRef`. |
| `phoneNumberSecretRef` | SecretKeySelector | nil | Registered phone number. Surfaced as `SIGNAL_ACCOUNT`. The agent also needs `SIGNAL_HTTP_URL`, set through `spec.env`. |
| `authTokenSecretRef` | SecretKeySelector | nil | Required, but hermes-agent does not read it. Surfaced as `SIGNAL_AUTH_TOKEN`. |

### `spec.profileStore`

Optional companion service for the Honcho dialectic profile store. The operator runs the Honcho API and its worker (`deriver`) in one Deployment. Honcho keeps its data in a Postgres database with the [pgvector](https://github.com/pgvector/pgvector) extension, which you provide.

#### `spec.profileStore.honcho`

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | *bool | `false` | Toggle. Enabling requires `apiKeySecretRef`. |
| `image.repository` | string | `"ghcr.io/plastic-labs/honcho"` | Honcho image. |
| `image.tag` | string | `"v3.9.0"` | Honcho image tag. Instances that store the old default `0.1.0`, which was never published, get `v3.9.0`. |
| `image.pullPolicy` | string | `IfNotPresent` | One of `Always`, `IfNotPresent`, `Never`. |
| `persistence.enabled` | *bool | `true` | Whether to create a PVC and mount it at `/data`. It holds only what `addProfileSnapshot` writes; the memory itself is in Postgres. An existing PVC is never changed or deleted by an upgrade or by turning this off. |
| `persistence.size` | string | `"5Gi"` | PVC size. |
| `persistence.storageClassName` | *string | nil | PVC storage class. |
| `resources` | ResourceRequirements | `{}` | Requests and limits of each Honcho container: the API, the worker and the `migrate` init container. |
| `apiKeySecretRef` | SecretKeySelector | nil | API key the agent uses to authenticate. Surfaced as `HONCHO_API_KEY` on the agent. Honcho checks it only when you set `AUTH_USE_AUTH=true` and `AUTH_JWT_SECRET`; the key is then a token signed with that secret. |
| `env` | []EnvVar (listType=map) | `[]` | Environment variables of the Honcho containers, see below. |
| `envFrom` | []EnvFromSource | `[]` | Secrets or ConfigMaps whose entries become environment variables of the Honcho containers. |
| `additionalEgress` | []NetworkPolicyEgressRule | `[]` | Egress rules appended to the NetworkPolicy of Honcho, for example the one to the database. |

Honcho reads its settings from the environment. It needs at least these two, best from a Secret:

| Variable | Value |
|---|---|
| `DB_CONNECTION_URI` | `postgresql+psycopg://<user>:<password>@<host>:5432/<database>`. The `migrate` init container brings the schema up to date at each start. The user must be allowed to create the `vector` extension, unless it exists already. While the database cannot be reached, the pod stays in `Init`. |
| `LLM_OPENAI_API_KEY` | Key for the default models and embeddings. For other providers see the [Honcho configuration](https://github.com/plastic-labs/honcho/blob/v3.9.0/.env.template). |

The NetworkPolicy of Honcho lets in only the agent. It lets out DNS and, under `egressPolicy: Open`, TCP/443, which is enough for a hosted model API. **The database needs its own rule in `additionalEgress`**, and so does a model on another port. Under `egressPolicy: Allowlist` list the model API there as well: the rules of `spec.security.networkPolicy` are for the agent only.

The agent receives `HONCHO_BASE_URL=http://<inst>-honcho:8000` automatically. It uses Honcho when its config says so:

```yaml
spec:
  config:
    raw:
      memory:
        provider: honcho
```

See [`examples/honcho`](../examples/honcho/) for a complete setup.

The Honcho-side PVC layout that Plan 4's `addProfileSnapshot` Job writes to is `/data/snapshots/<profileID>/<RFC3339-timestamp>.json` (relative to the Honcho container, which mounts the PVC at `/data`).

### `spec.tailscale`

Exposes the hermes gateway over a Tailscale tailnet via an operator-managed sidecar. The sidecar's wiring status is reported via the `TailscaleReady` condition.

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | *bool | `false` | Turns on the operator-managed Tailscale sidecar. |
| `mode` | string | `serve` | How the gateway is exposed over the tailnet. Only `serve` is implemented today (private tailnet exposure with a Tailscale TLS cert). |
| `authKey.secretRef` | SecretKeySelector | nil | Secret key holding a reusable, ephemeral Tailscale auth key. Surfaced to the sidecar as `TS_AUTHKEY`. Required when `enabled=true`. |
| `hostname` | string | `""` | Overrides the tailnet/MagicDNS hostname. Defaults to `metadata.name`. Must be a DNS label (lowercase alphanumeric and `-`, max 63 chars). |
| `image.repository` | string | `"tailscale/tailscale"` | Tailscale sidecar image. |
| `image.tag` | string | `"v1.86.2"` | Tailscale sidecar image tag. |
| `image.pullPolicy` | string | `IfNotPresent` | One of `Always`, `IfNotPresent`, `Never`. |
| `resources` | ResourceRequirements | `{}` | Sidecar container resource requests/limits. |

### HermesInstance status

| Field | Type | Description |
|---|---|---|
| `status.observedGeneration` | `int64` | Most recent `metadata.generation` that the controller has fully reconciled. |
| `status.phase` | `string` | Short human-readable status. Values: `Pending`, `Ready`, `Degraded`, `Suspended`. |
| `status.replicas` | `int32` | Latest observed StatefulSet replica count. |
| `status.readyReplicas` | `int32` | Latest observed ready-replica count. |
| `status.conditions` | `[]metav1.Condition` (listType=map, listMapKey=type) | Subsystem readiness conditions. See `docs/conditions.md` for the full catalogue. Condition types: `StorageReady`, `ConfigReady`, `SecretsReady`, `NetworkPolicyReady`, `RBACReady`, `ServiceReady`, `PDBReady`, `HPAReady`, `IngressReady`, `HTTPRouteReady`, `ServiceMonitorReady`, `PrometheusRuleReady`, `Ready`. |

---

## HermesClusterDefaults

**API group / version:** `hermes.agent/v1`
**Kind:** `HermesClusterDefaults`
**Scope:** Cluster-scoped
**Short name:** `hcd`
**Categories:** `hermes`, `agents`
**Singleton constraint:** `metadata.name` must be `cluster`. The validating webhook rejects any other name.

HermesClusterDefaults provides cluster-wide defaults applied by the defaulting webhook when a HermesInstance leaves a field nil. An explicit value on the instance always wins. Only one instance of this resource should exist, named `cluster`.

### hcd spec.image

Same schema as `HermesInstance.spec.image`. Used as the cluster-wide default image when `spec.image` is omitted on an instance.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.image.repository` | `string` | `ghcr.io/stubbi/hermes-agent` | Default container image repository for all instances. |
| `spec.image.tag` | `string` | `latest` | Default image tag. |
| `spec.image.pullPolicy` | `string` (enum) | `IfNotPresent` | Default pull policy. Allowed: `Always`, `IfNotPresent`, `Never`. |

### hcd spec.registry

Image-pull secret hints applied when the instance does not override.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.registry.pullSecretName` | `string` | `""` | When non-empty, added to every instance's `pod.spec.imagePullSecrets` (unless the instance overrides). |

### hcd spec.storage

Same schema as `HermesInstance.spec.storage`. Used as the cluster-wide default when the instance leaves `spec.storage` nil.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.storage.persistence.enabled` | `*bool` | `true` | Default persistence enablement for all instances. |
| `spec.storage.persistence.size` | `string` | `1Gi` | Default PVC size for all instances. |
| `spec.storage.persistence.storageClassName` | `*string` | `nil` | Default StorageClass. When nil, the cluster default is used. |

### hcd spec.security

Defaults the defaultable subset of `SecuritySpec`. Note: hardened security contexts (`readOnlyRootFilesystem`, dropped capabilities, etc.) are operator-baked and cannot be defaulted from here.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.security.serviceAccount.annotations` | `map[string]string` | `nil` | Default annotations applied to every operator-created ServiceAccount (IRSA, GKE WI, Azure WI, etc.). |
| `spec.security.networkPolicy.enabled` | `*bool` | `nil` (operator default `true` applies) | Default value for whether per-instance NetworkPolicies are created. |
| `spec.security.networkPolicy.allowDNS` | `*bool` | `nil` (operator default `true` applies) | Default value for whether the DNS egress rule is emitted. |
| `spec.security.networkPolicy.egressPolicy` | `string` (enum) | `""` (operator default `Open` applies) | Default egress baseline for instances that leave it unset. Allowed: `Open`, `Allowlist`. |
| `spec.security.caBundle.configMapName` | `string` | `""` | Default ConfigMap name for the CA bundle. |
| `spec.security.caBundle.secretName` | `string` | `""` | Default Secret name for the CA bundle. |
| `spec.security.caBundle.key` | `string` | `ca.crt` | Default data-map key for the PEM bundle. |

### hcd spec.observability

Defaults the defaultable subset of `ObservabilitySpec`. Uses the same nested types as `HermesInstance.spec.observability`.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.observability.metrics.enabled` | `*bool` | `true` | Default metrics enablement. |
| `spec.observability.metrics.port` | `int32` | `9090` | Default metrics port. |
| `spec.observability.metrics.secure` | `*bool` | `false` | Default metrics security. |
| `spec.observability.serviceMonitor.enabled` | `*bool` | `false` | Default ServiceMonitor enablement. |
| `spec.observability.serviceMonitor.labels` | `map[string]string` | `nil` | Default extra labels for ServiceMonitor. |
| `spec.observability.serviceMonitor.interval` | `string` | `30s` | Default scrape interval. |
| `spec.observability.serviceMonitor.scrapeTimeout` | `string` | `10s` | Default scrape timeout. |
| `spec.observability.prometheusRule.enabled` | `*bool` | `false` | Default PrometheusRule enablement. |
| `spec.observability.prometheusRule.additionalRules` | `[]PrometheusRule` | `[]` | Default additional alert rules. |
| `spec.observability.logging.format` | `string` (enum) | `text` | Default log format. Allowed: `text`, `json`. |
| `spec.observability.logging.level` | `string` (enum) | `info` | Default log level. Allowed: `trace`, `debug`, `info`, `warn`, `error`. |

### hcd spec.networking

Defaults the defaultable subset of `NetworkingSpec`.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.networking.service.type` | `string` (enum) | `""` (operator default `ClusterIP` applies) | Default Service type for all instances. Allowed: `ClusterIP`, `NodePort`, `LoadBalancer`. |
| `spec.networking.networkPolicy.enabled` | `*bool` | `nil` | Default NetworkPolicy enablement (duplicated from `spec.security.networkPolicy` for convenience; instance-level `spec.security.networkPolicy` takes precedence). |
| `spec.networking.networkPolicy.allowDNS` | `*bool` | `nil` | Default DNS egress rule enablement. |

### hcd spec.resources

Same schema as `HermesInstance.spec.resources`. Provides cluster-wide default resource requests and limits when the instance leaves `spec.resources` nil, and sits between the instance and the operator's built-in floor.

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.resources.requests` | `corev1.ResourceList` | `nil` | Default resource requests (e.g. `cpu: 100m`, `memory: 128Mi`). |
| `spec.resources.limits` | `corev1.ResourceList` | `nil` | Default resource limits (e.g. `cpu: 500m`, `memory: 512Mi`). |
| `spec.resources.applyOperatorDefaults` | `*bool` | `nil` | Cluster-wide opt-out from the operator's built-in floor. Instances that set it themselves win. |

### HermesClusterDefaults status

| Field | Type | Description |
|---|---|---|
| `status.observedGeneration` | `int64` | Most recent `metadata.generation` that the controller has fully reconciled. |
| `status.conditions` | `[]metav1.Condition` (listType=map, listMapKey=type) | Singleton readiness conditions. See `docs/conditions.md` for the full catalogue. Condition type: `Ready`. |

---

## HermesSelfConfig

Agent-driven, audited mutation API. Validated against the parent
`HermesInstance.spec.selfConfigure` policy and applied via Server-Side Apply
with field manager `hermes.agent/selfconfig`.

### Spec

| Field | Type | Required | Description |
|---|---|---|---|
| `instanceRef` | string | yes | Name of the parent `HermesInstance` in the same namespace. |
| `addSkills[]` | list | no | uv-compatible source specifiers appended to `HermesInstance.spec.skills`. SSA list-map key: `source`. |
| `addSkills[].source` | string | yes (per item) | e.g. `git+https://github.com/foo/skill@v1.2`. |
| `addSkills[].version` | string | no | Audit-only human label. |
| `patchConfig` | `apiextensions/v1.JSON` | no | JSON merge patch (RFC 7396) written to the workspace ConfigMap key `selfconfig.yaml`. Layered onto `~/.hermes/config.yaml` at agent startup. |
| `addEnvVars[]` | list | no | Environment variables appended to `HermesInstance.spec.env`. SSA list-map key: `name`. |
| `addEnvVars[].name` | string | yes | C-identifier (`^[A-Za-z_][A-Za-z0-9_]*$`). |
| `addEnvVars[].value` | string | no | Literal value. Mutually exclusive with `valueFrom`. |
| `addEnvVars[].valueFrom.secretKeyRef` | object | no | Resolve from `Secret` key. |
| `addEnvVars[].valueFrom.configMapKeyRef` | object | no | Resolve from `ConfigMap` key. |
| `addWorkspaceFiles[]` | list | no | Files materialised under `~/.hermes/workspace/`. Nested paths supported via `/` → `__` ConfigMap-key encoding. |
| `addWorkspaceFiles[].path` | string | yes | Relative path. |
| `addWorkspaceFiles[].content` | string | no | Literal file body. |
| `addProfileSnapshot` | object | no | Write a Honcho profile snapshot. Requires `HermesInstance.spec.profileStore.honcho.enabled=true`. |
| `addProfileSnapshot.profileID` | string | yes | Honcho profile identifier. |
| `addProfileSnapshot.data` | string | yes | Opaque payload written verbatim to `/data/snapshots/<profileID>/<RFC3339>.json`. |

### Status

| Field | Type | Description |
|---|---|---|
| `observedGeneration` | int64 | Spec generation the controller last processed. |
| `phase` | enum | One of `Pending`, `Applied`, `Denied`. |
| `appliedAt` | timestamp | Time of the most recent successful SSA write. |
| `denyReason` | string | Populated when `phase=Denied`. |
| `appliedFields[]` | list of strings | Dotted paths SSA touched, e.g. `spec.env[name=FINANCE_TZ]`. |
| `conditions[]` | `[]metav1.Condition` | Standard k8s conditions. Types: `Applied`, `Denied`, `Pending`. |

### Policy model

Allowed mutations are governed by the parent's `selfConfigure` block:

```yaml
spec:
  selfConfigure:
    enabled: true
    allowedActions: [skills, config, envVars, workspaceFiles, profiles]
    protectedKeys:
      - "provider.apiKey"
      - "*.secret*"
      - "gateways.telegram.token"
```

- `enabled: false` (or unset) → every SelfConfig is `Denied` with reason `selfconfig disabled on parent`.
- `allowedActions` is the closed set of permitted mutation categories.
- `protectedKeys` are glob patterns matched against the dotted JSON path of `patchConfig` (gobwas/glob, `.` is the segment separator). `**` crosses segments but is not a globstar: `a.**.b` does not match `a.b`; write `a.{**.,}b` for that.

### Field-manager contract

The reconciler writes via `client.Apply` with field owner `hermes.agent/selfconfig`. It owns only the paths the SelfConfig touches: never `spec.image`, `spec.storage`, `spec.gateways`, etc. Other field managers (FluxCD, Argo CD, kubectl users) co-own their own paths and are not disturbed. By default conflicts are surfaced as `Denied`. To force ownership, set `metadata.annotations["hermes.agent/force-ownership"]: "true"` on the SelfConfig.
