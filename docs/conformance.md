# Conformance Suite

The `test/conformance/` tree is what makes hermes-operator a v1, not a v0.1.
Five categories of test mechanically defend the v1 stability commitments
documented in spec §11.

## Categories

### Negative tests (`negative_test.go`)

Every webhook deny path has a row in `negativeCases`. Adding a new validator
rule requires adding a row; CI fails if you forget. The table covers:

- `selfConfigure.enabled` without `protectedKeys` (spec §7.3)
- `config.raw` and `config.configMapRef` mutual exclusion (spec §7.3)
- Invalid storage quantity strings (`1XB`, whitespace, etc.)
- Empty `image.repository` with no `HermesClusterDefaults`
- Gateways `.enabled: true` without `tokenSecretRef`
- `backup.onDelete: true` without `backup.s3`
- `autoUpdate.enabled` with empty `source.registry`
- `migration.fromOpenClaw` with missing or doubled source
- Probe `successThreshold > 1` on liveness/startup probes
- `networking.ingress.enabled` without hosts
- HPA `minReplicas > maxReplicas`
- PDB `minAvailable` and `maxUnavailable` set simultaneously
- `restoreFrom` mutation after `status.restoredFrom` is set (immutability)
- `HermesSelfConfig.instanceRef` to non-existent instance
- `HermesSelfConfig` touching a protected key
- `HermesSelfConfig` with an unknown action type
- `HermesClusterDefaults` name not `cluster`
- `HermesClusterDefaults.storage.storageClassName` invalid

### Idempotency (`idempotency_test.go`)

For each of 10 manifests in `testdata/`, apply once → wait Ready → trigger 10
forced reconciles via no-op annotation pokes → assert `metadata.generation`
and `metadata.resourceVersion` on every managed resource is unchanged from the
post-first-reconcile fingerprint. This is the test that would have caught
openclaw's #437 before it shipped.

A generation bump means a builder reintroduced server-side default drift; a
resourceVersion bump without generation means an `r.Update()` slipped past
Reconcile Guard.

### Upgrade-path matrix (`upgrade_test.go`)

`make conformance-upgrade` builds the newest release before HEAD from its tag,
installs it with the chart of that tag, and creates a `HermesInstance` and a
`HermesSelfConfig`. When the instance is Ready it writes a file to the data
volume and upgrades the operator to HEAD. Then it asserts that:

- the new operator applies a change to the instance, and it is Ready again;
- the volume claim is the same one and the file is still there;
- the variable from the self-config request is still set.

The log says whether the upgrade alone restarted the agent. Set
`CONFORMANCE_UPGRADE_FROM=vX.Y.Z` to start from an older release.

### GitOps coexistence (`gitops_test.go`)

Two field managers write to one `HermesInstance`: a FluxCD-style server-side
apply that forces conflicts, and `HermesSelfConfig` requests. In 10 rounds a
request changes its variable and the same manifest is synced 5 times. Both
values must stay, and a sync without a change must not raise
`metadata.generation`. A later change from Git must arrive in the StatefulSet,
and a request for a variable that Git owns must end in `Denied`.

### Failure injection (`failure_injection_test.go`)

The operator process gets `SIGKILL` on the kind node while it works through a
batch of 60 instances: once while they are created and three times while they
are changed. After every restart all of them must reach the new state. An agent
that runs the whole time must keep its pod, and its managed resources must not
change. The test fails if no kill interrupted the creation or none interrupted a
change.

Not covered yet: self-config requests, and the backup-on-delete finalizer, which
needs an S3 server in the cluster.

### A category without specs fails

The make targets set `CONFORMANCE_REQUIRED`. With it, a run that executes no spec
fails: a focus that matches nothing, a missing cluster, or specs that all skip
themselves.

## Running locally

```bash
make conformance-kind-up
make conformance-install IMG=hermes-operator:dev
make conformance              # all categories except the upgrade
make conformance-negative     # one category
make conformance-idempotency
make conformance-upgrade
make conformance-gitops
make conformance-failure
make conformance-kind-down
```

## What CI does

- **PRs touching `test/conformance/`**: runs all five categories. Advisory.
- **Nightly on `main`**: runs all five. Required to be green before the next
  release.
- **On tag `v*`**: runs all five. Required.

## When to add a row

| Triggering change                                | Add to                       |
|--------------------------------------------------|------------------------------|
| New webhook validation rule                      | `negativeCases` table        |
| New `HermesInstance` sub-spec                    | new file under `testdata/`   |
| New optional sub-spec → exercise in idempotency  | new row in `idempotencyCorpus` |
| New CR kind                                      | scaffold a `*_test.go` like `negative_test.go` |
| New finalizer / reconcile path                   | new `It("...")` in `failure_injection_test.go` |
| Deliberate breaking change in a release          | the assertion in `upgrade_test.go` + CHANGELOG note |

## What this suite does NOT cover

- Performance and resource consumption (see `internal/{resources,controller}/*_bench_test.go`).
- Security scanning (gosec + Trivy run in `ci.yaml`).
- Cosign + SBOM verification (`verify-signing.yaml`).
- OperatorHub bundle validation (`operator-sdk bundle validate`,
  `make bundle-validate`).
