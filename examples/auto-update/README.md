# OCI-registry auto-update with rollback

Auto-update polls the OCI registry on a `pollInterval`, picks the highest
tag in the channel (here, `0.x`: anything `0.*.*`), takes a pre-update
backup, and rolls the StatefulSet forward. If the new image fails
readiness probes more than `probeFailureThreshold` times within the
deadline, the operator rolls back automatically and records the failed
tag in `status.autoUpdate.lastFailedTag` to suppress retries.

## Prerequisites

```bash
kubectl create namespace agents

kubectl create secret generic hermes-s3-creds \
  -n agents \
  --from-literal=S3_ACCESS_KEY_ID=REPLACE \
  --from-literal=S3_SECRET_ACCESS_KEY=REPLACE \
  --from-literal=RESTIC_PASSWORD=REPLACE
```

A reachable S3 bucket is required because `backupBeforeUpdate: true`
(default) takes a pre-update snapshot. See
[`backup-s3/`](../backup-s3/) for a kind-local S3 setup if you need
one.

## Apply

```bash
kubectl apply -n agents -f hermesinstance.yaml
```

## Watching it roll forward

```bash
kubectl get hi auto-update -n agents \
  -o jsonpath='{.status.conditions[?(@.type=="AutoUpdated")]}' | jq
# reason UpToDate         no newer tag in the channel
# reason RolloutInFlight  the pre-update backup is done, the new tag is rolling out
# reason Confirmed        the new tag passed its readiness probe

kubectl get hi auto-update -n agents \
  -o jsonpath='{.status.autoUpdate}' | jq
# currentTag, targetTag, lastSuccessTag, lastFailedTag, lastCheckTime
```

`v0.16.0` is the only version published so far, so this example reports
`UpToDate` until the next one.

## Forcing a rollback test

To verify the rollback path, use a registry you control. Copy the agent image
there as `v0.16.0`, and push an image that never becomes ready (for example,
one whose entry point exits immediately) under a higher version, such as
`v0.16.1`. Then point both `spec.image.repository` and
`spec.autoUpdate.source.registry` at that repository: tags are listed from
`source.registry`, and the image is pulled from `spec.image.repository`.

At the next poll the operator rolls forward to `v0.16.1`, sees the probe
failures, rolls back, and surfaces `AutoUpdateRolledBack=True`. The channel is a
semver range, so a tag that is not a version (`broken-1.x`) cannot be selected.

## Clearing a suppressed failure

If `lastFailedTag` is set and you have manually fixed the upstream image
problem, clear the suppression with a status subresource patch:

```bash
kubectl patch hi auto-update -n agents \
  --subresource=status --type=json \
  -p='[{"op":"remove","path":"/status/autoUpdate/lastFailedTag"}]'
```

The next poll will retry the previously-failed tag.
