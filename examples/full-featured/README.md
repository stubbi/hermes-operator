# Full-featured `HermesInstance`

A deliberately maximal example: every top-level sub-spec is exercised at
least once, except the deprecated `spec.runtime`. **Do not copy this into
production as-is**: it is for discovery. Start from
[`minimal/`](../minimal/) and add only what you need.

## Prerequisites

This example references several Secrets that you must create first:

```bash
kubectl create namespace agents

# Gateway tokens (placeholder values: replace with real ones).
kubectl create secret generic hermes-telegram \
  -n agents --from-literal=token=REPLACE_WITH_TELEGRAM_BOT_TOKEN
kubectl create secret generic hermes-discord \
  -n agents --from-literal=token=REPLACE_WITH_DISCORD_BOT_TOKEN

# S3 backup credentials.
kubectl create secret generic hermes-s3-creds \
  -n agents \
  --from-literal=S3_ACCESS_KEY_ID=REPLACE \
  --from-literal=S3_SECRET_ACCESS_KEY=REPLACE \
  --from-literal=RESTIC_PASSWORD=REPLACE

# Honcho secrets.
kubectl create secret generic hermes-honcho \
  -n agents --from-literal=apiKey=REPLACE
kubectl create secret generic hermes-honcho-env -n agents \
  --from-literal=DB_CONNECTION_URI=postgresql+psycopg://USER:PASSWORD@honcho-postgres:5432/DATABASE \
  --from-literal=LLM_OPENAI_API_KEY=REPLACE

# Tailscale auth key (must be REUSABLE + EPHEMERAL; see the main README).
kubectl create secret generic hermes-tailscale \
  -n agents --from-literal=authKey=REPLACE_WITH_TS_AUTH_KEY

# Environment read through envFrom.
kubectl create configmap hermes-env \
  -n agents --from-literal=LOG_FORMAT=json
```

## Apply

```bash
kubectl apply -n agents -f hermesinstance.yaml
```

## What this exercises

| Sub-spec | What |
|---|---|
| `image` | Pinned tag. |
| `config` | Raw inline. |
| `workspace` | Two seeded files. |
| `resources` | Explicit requests + limits. |
| `security` | Pod + container security context, SA annotation (IRSA), NetworkPolicy egress allow-list. |
| `storage` | 50Gi GP3 PVC. |
| `networking` | Service type, Ingress off. |
| `observability` | Metrics + ServiceMonitor. |
| `availability` | PDB + HPA + topology spread. |
| `probes` | Custom liveness/readiness. |
| `backup` | Scheduled + on-delete + pre-update, with history limit. |
| `gateways` | Telegram + Discord. |
| `profileStore` | Honcho with persistence and an external Postgres. |
| `tailscale` | Serve mode: gateway exposed on the tailnet with a Tailscale TLS cert. |
| `autoUpdate` | Channel-pinned with rollback. |
| `selfConfigure` | Enabled with a strict `protectedKeys`. |
| `scheduling` | Node selector + toleration. |
| `initContainers` | One custom init. |
| `sidecars` | One custom sidecar. |
| `extraVolumes` / `extraVolumeMounts` | Extra emptyDir for tracing. |
| `envFrom` / `env` | A configMapRef + a literal env var. |
| `suspended` | Set to `false` (default): flip to `true` to scale to zero. |

### Planned (not yet in the v1 CRD)

A first-class `spec.webTerminal` field is on the roadmap, tracked in
[#42](https://github.com/stubbi/hermes-operator/issues/42). It is not yet
exposed on the v1 CRD, so setting it has no effect (the apiserver prunes
unknown fields). Until it lands, run a web-terminal container through the
generic `spec.sidecars` escape hatch.

`kubectl describe hi full-featured` lists one condition per subsystem and the
overall `Ready`. `RestoreApplied`, `MigrationCompleted` and
`AutoUpdateRolledBack` are absent because nothing triggers them.
