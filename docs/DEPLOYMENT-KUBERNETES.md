# Deploying fleet on Kubernetes

> The first-class Kubernetes path (issue #989 /
> [ADR-0049](adr/0049-kubernetes-backend-split-control-plane.md)): the fleet
> control plane as a single-replica Deployment, with agent sandboxes running as
> **ephemeral pods** via the pluggable sandbox backend
> (`FLEET_SANDBOX_BACKEND=kubernetes`). The single-box podman install
> ([`DEPLOYMENT.md`](DEPLOYMENT.md)) remains the default and an equally
> supported path; come here when Kubernetes is your platform standard.
>
> **This page is the engine side.** For a complete client bundle already shaped
> for this path — the two Containerfiles, a documented values overlay, and an
> empty-cluster-to-working-fleet walkthrough — fork
> [`ElcanoTek/example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config).
> It is the Kubernetes sibling of
> [`ElcanoTek/example-config`](https://github.com/ElcanoTek/example-config),
> which targets the single-box podman install. Reading both together is the
> fastest way to see which parts of a bundle are deployment-shaped and which
> are not.

## The model

Same agent loop, same security model, one backend switch:

| Piece | Where it runs |
| --- | --- |
| fleet control plane (chat + orchestrator + MCP broker) | one Deployment replica — **never more**; the scheduler leases and worker semaphore are single-owner, and a second `fleet serve` on the same database refuses at start ([ADR-0122](adr/0122-one-server-owns-the-database.md)) |
| Agent sandboxes (bash, run_python, file ops) | **ephemeral pods**, one per turn / sealed run / persistent-REPL conversation, created and exec'd by the control plane over the apiserver |
| MCP credentials | the control-plane process, always (ADR-0003) — sandbox pods carry no env, no secrets, no service-account token |
| Workspace | one **ReadWriteMany** PVC mounted at the *same absolute path* in the control plane and every sandbox pod |

```
            browser ──TLS──▶ Ingress ──▶ web (optional) ──▶ fleet Service
                                                             │ chat :8080
                                                             │ orchestrator :8000
        ┌────────────────────────────────────────────────────┴──────────┐
        │  fleet control plane pod (1 replica, Recreate)                │
        │  agent loop · scheduler · MCP broker (credentials stay here)  │
        └───────┬──────────────────────────────┬────────────────────────┘
                │ pods/exec (WebSocket)        │ Postgres (managed, or the
                ▼                              ▼  chart's eval StatefulSet)
   fleet-sandbox-<hex> pods (ephemeral)    one database: chat + sched
   read-only rootfs · non-root · no caps
   no ServiceAccount token · egress by label
                │
                └── workspace PVC (RWX) — same path as the control plane
```

The backend is selected by `FLEET_SANDBOX_BACKEND` (`podman`, the default, or
`kubernetes`), overriding the bundle manifest's `sandbox.backend` — exactly the
precedence `FLEET_SANDBOX_RUNTIME` / `sandbox.runtime` uses
([SANDBOX-RUNTIMES.md](SANDBOX-RUNTIMES.md)). An unrecognized value refuses to
boot; there is no silent fallback.

**Fail-closed preflight.** With `kubernetes` selected, fleet refuses to start
unless, at boot: the apiserver is reachable with valid credentials; RBAC grants
`create/get/list/delete pods` and **both** `create` and `get` on `pods/exec` in
the sandbox namespace; the workspace claim exists; the sealed-egress
NetworkPolicy object exists; and the RuntimeClass exists when one is configured.
`fleet validate-config` runs the same cluster checks.

`get pods/exec` is the one people get wrong when hand-writing a Role. fleet
streams exec over a WebSocket upgrade, which is an HTTP **GET**, and the
apiserver derives the RBAC verb from the method — so `get` is what every
`bash` / `run_python` / file-tool call is actually authorized against. A Role
granting only `create` passes the rest of the preflight and then 403s on the
first tool call. The preflight now checks both verbs, so this fails at boot
where you can see it.

Beyond the verbs above the preflight also GETs three objects directly, so the
Role needs `get` on `persistentvolumeclaims` and `networkpolicies` in that
namespace, plus cluster-scoped `get runtimeclasses` when a RuntimeClass is
configured. The chart grants all of these; a hand-written Role must too.

## The two images

Every fleet release publishes both images to GHCR — multi-arch (amd64,
arm64), signed with keyless cosign by the release workflow, with an SPDX SBOM
attached as a signed attestation and SLSA build provenance
([RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md), ADR-0100):

| Image | What it is |
| --- | --- |
| `ghcr.io/elcanotek/fleet:<tag>` | the control plane: the release's static `fleet` binary (web UI embedded — ADR-0091), git, python3, chromium-headless and the postgres client, the generic bundle at `/opt/fleet/client`. Built from `deploy/fleet.Containerfile` around the SAME binary the release publishes for download. |
| `ghcr.io/elcanotek/fleet-sandbox:<tag>` | the generic bundle's sandbox image (`config/default/sandbox/Containerfile`) |

The chart defaults to both at one release tag. Verify them before you deploy
— by digest, against the release workflow's identity:

```sh
for img in fleet fleet-sandbox; do
  cosign verify ghcr.io/elcanotek/$img:v2026.11.07.3 \
    --certificate-identity https://github.com/ElcanoTek/fleet/.github/workflows/release.yml@refs/heads/main \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
done
gh attestation verify oci://ghcr.io/elcanotek/fleet:v2026.11.07.3 --repo ElcanoTek/fleet   # SLSA provenance
```

**Your client bundle.** Build on the published images rather than from
source, and push to a registry your nodes can pull from (ECR, GAR, ACR, GHCR,
…; a `localhost/` tag cannot work outside a single-node kind cluster):

```dockerfile
# Control plane with your bundle baked in (or mount it from a volume at
# FLEET_CLIENT_CONFIG_DIR instead — either satisfies ADR-0006).
FROM ghcr.io/elcanotek/fleet:v2026.11.07.3
COPY --chown=1000:1000 . /opt/fleet/client
```

```sh
# Sandbox: a bundle whose sandbox/Containerfile starts
#   ARG FLEET_SANDBOX_BASE=ghcr.io/elcanotek/fleet-sandbox:latest
#   FROM ${FLEET_SANDBOX_BASE}
# layers its packages on the release image:
FLEET_SANDBOX_BASE=ghcr.io/elcanotek/fleet-sandbox@sha256:<digest from release.json> \
  FLEET_CLIENT_CONFIG_DIR=/path/to/bundle scripts/build-sandbox-image.sh
podman tag localhost/fleet-sandbox-acme:latest REGISTRY/fleet-sandbox-acme:v1
podman push REGISTRY/fleet-sandbox-acme:v1
```

(Or let CI publish a bundle's sandbox image — see
`.github/workflows/publish-sandbox-image.yml`.) Set `image.repository` /
`image.tag` and `sandbox.image` to your images.

There is no separate web image any more: the chart exposes the fleet pod's web
port (`FLEET_WEB_ADDR=0.0.0.0:3000`) and points the Ingress at it. Upgrading a
release that set `web.enabled=true`: see the chart README's "Upgrading from a
chart with a `web:` block" section.

## 15-minute path (kind)

Prereqs: `kind`, `kubectl`, `helm`, and an OpenRouter API key.

```sh
# 1. A cluster.
kind create cluster --name fleet

# 2. Nothing to build: the chart pulls the release's published images.
TAG=v2026.11.07.3   # the release to run — https://github.com/ElcanoTek/fleet/releases

# 3. Secrets (the API key; DB URLs come from the chart's eval Postgres).
kubectl create namespace fleet
kubectl -n fleet create secret generic fleet-secrets \
  --from-literal=OPENROUTER_API_KEY=sk-or-... \
  --from-literal=APP_SESSION_SECRET="$(openssl rand -hex 32)"   # web sign-in

# 4. Install. kind is single-node, so the default (ReadWriteOnce) storage
#    class works for the shared workspace — every pod lands on the one node.
#    The default network mode is open, and fleet refuses to start in it
#    without the open-egress policy, so create that too.
helm install fleet deploy/helm/fleet --namespace fleet \
  --set image.tag="$TAG" \
  --set 'workspace.accessModes={ReadWriteOnce}' \
  --set networkPolicies.openEgress.create=true \
  --set postgres.enabled=true \
  --set config.existingSecret=fleet-secrets

# 5. Watch boot — the sandbox preflight logs its verdict before serving. The
#    pod restarts once or twice while Postgres initializes; that is expected.
kubectl -n fleet rollout status deploy/fleet
kubectl -n fleet logs deploy/fleet | grep -E 'sandbox|preflight'

# 6. Create your sign-in (it prompts for a password), open the web UI, and
#    watch a sandbox pod appear for the turn.
kubectl -n fleet exec -it deploy/fleet -- fleet admin add you@example.com
kubectl -n fleet port-forward svc/fleet 3000:3000 &     # http://localhost:3000
kubectl -n fleet get pods -l app.kubernetes.io/name=fleet-sandbox -w
```

A chat turn that runs bash or python creates a `fleet-sandbox-<hex>` pod,
execs into it, and deletes it when the turn ends. Cancelling a turn deletes
the pod immediately (zero grace) — the same poison-and-retire containment the
podman backend guarantees (#796).

## Production checklist

1. **Storage: the workspace claim must be ReadWriteMany** (EFS, NFS, CephFS,
   Azure Files). A ReadWriteOnce class only works when every pod shares one
   node (kind). Verify:
   `kubectl -n fleet get pvc fleet-workspace -o jsonpath='{.spec.accessModes}'`.
2. **Database: managed Postgres.** Put `DATABASE_URL` (one database; fleet
   creates its schemas `chat` and `sched` in it — the role needs CREATE on
   the database) in your `config.existingSecret` and leave
   `postgres.enabled=false`. The chart's Postgres is an evaluation
   convenience: one replica, one PVC, one database `fleet`, no backups. A
   release whose in-cluster Postgres was installed before #2049 holds two
   databases (`chat`, `sched`) and no `fleet` database, which this chart no
   longer supports: reinstall it, or move the data by hand (see
   [ONE-DATABASE.md](ONE-DATABASE.md)).
3. **NetworkPolicy enforcement is your CNI's job.** fleet verifies the
   deny-all policy *object* exists; only a CNI that implements NetworkPolicy
   (Calico, Cilium, the EKS VPC CNI's network-policy agent, GKE Dataplane V2,
   Azure CNI with policy) makes it real. Verify from a sealed sandbox:
   ```sh
   kubectl -n fleet run seal-test --restart=Never --rm -it \
     --labels=app.kubernetes.io/name=fleet-sandbox,fleet.elcanotek.com/egress=none \
     --image=busybox -- wget -T 5 -q -O- https://example.com && echo "NOT SEALED"
   ```
   A CNI that enforces the policy makes that request fail, usually at the name
   lookup (`bad address`), because DNS is sealed too.
4. **Shape open-sandbox egress.** Non-lockdown sandboxes are labeled
   `egress=open`, and no policy selects them until you create one, so in the
   default `open` network mode fleet refuses to boot without it. Set
   `networkPolicies.openEgress.create=true` with your cluster/node CIDRs in
   `blockedCIDRs` so an open sandbox can reach the internet (PyPI etc.) but not
   your Services.
5. **Registry, not build-on-box.** Both images in a registry the nodes pull
   from — the published GHCR images by default (public, anonymous pulls);
   set `sandbox.kubernetes.imagePullSecret` for your own private registry (on
   EKS, node-role ECR access covers sandbox pulls without a secret). Verify
   the images' signatures before rollout (above), and pin by release tag or
   digest — never `:latest`.
6. **Hypervisor isolation** (optional): install Kata Containers on the sandbox
   nodes, create a `kata` RuntimeClass, set
   `sandbox.kubernetes.runtimeClass=kata`. Preflighted fail-closed, mirroring
   `FLEET_SANDBOX_RUNTIME` (ADR-0010). Note `FLEET_SANDBOX_RUNTIME` itself is
   a podman knob and is **refused** under this backend.
7. **One replica.** Do not add an HPA or `replicas: 2` for the control plane.
   Scale work by raising `FLEET_MAX_CONCURRENT_AGENTS` and giving the sandbox
   namespace more node capacity; scale the control plane vertically
   (`resources` in values). Size for peak: the control plane runs the agent
   loop + brokers; the sandboxes' cost lives in their own pods, so warm-pool
   pods hold their requests while parked — size `FLEET_SANDBOX_WARM_SIZE`
   accordingly.
8. **Give runners their own node pool.** Label (and usually taint) a dedicated
   pool, then set `sandbox.kubernetes.nodeSelector` + `.tolerations` in the
   chart — sandbox pods pin there and autoscale the pool, while the control
   plane stays on your general nodes. This is the horizontal scaling story:
   more runner capacity is a bigger pool, never a second fleet.
9. **Client IPs behind the Ingress.** The chart's Ingress sends every path
   (`/`) to the fleet pod's web port (ADR-0091). The web listener calls chat
   and the orchestrator in-process without forwarding `X-Forwarded-For`, so
   the backends see every browser request as loopback whatever
   `FLEET_TRUSTED_PROXIES` says: per-client rate limits and
   `FLEET_IP_ALLOWLIST`/`DENYLIST` cannot tell browsers apart (exactly as
   behind the old separate web Deployment). Filter browser clients at the
   ingress controller instead.
   - Password sign-in is the exception: the web listener limits attempts per
     client address itself, reading `X-Forwarded-For` only from the proxies
     `FLEET_TRUSTED_PROXIES` names. The chart sets none, so the web listener
     sees the ingress controller's pod address, which is private, and skips
     the per-address limit (logging one warning); sign-in is then bounded by
     the backend's process-wide guard alone. To limit it per browser, set
     `FLEET_TRUSTED_PROXIES` to the addresses your ingress controller pods
     connect from, and make sure the controller sets `X-Forwarded-For`. The
     setting takes single IPs, not ranges, so this suits controller pods
     with stable addresses (for example host-network pods on fixed nodes).
   - A route you add yourself straight to the orchestrator port (the public
     `/v1` API) is the same case: name the proxy that connects to it.
   - Set `FLEET_PUBLIC_BASE_URL` (`https://fleet.example.com`) in `env`. The
     web listener reads `X-Forwarded-Host` and `X-Forwarded-Proto` only from a
     loopback peer or one `FLEET_TRUSTED_PROXIES` names, so behind an ingress
     without either it sees plain HTTP: sign-in cookies lose `Secure`,
     redirects and the OIDC callback URL use `http://`. The public origin
     makes all of those exact.
10. **Run `fleet validate-config`** (`kubectl -n fleet exec deploy/fleet --
    fleet validate-config`) after any config change: it runs the same
    fail-closed preflight boot does, plus everything else the verb checks.

## Health probes

The chart runs one replica, so a probe failure is never contained: a failing
readiness probe takes the whole UI and API out of the Service, and a failing
liveness probe restarts the pod, killing every in-flight turn and task. Each
probe therefore asks the endpoint that answers its own question, on the chat
port (8080):

| Probe | Path | Fails when | Timing |
| --- | --- | --- | --- |
| startup | `/livez` | the listener is not up yet; it comes up last, after migrations and the sandbox preflight | every 10s, `startupProbeFailureThreshold` × 10s budget (default 10 minutes) |
| readiness | `/readyz` | a database ping fails, or the pod is draining on SIGTERM (`207` — only the sandbox or disk check degraded — still passes) | every 10s, 10s timeout, 6 failures (a minute) |
| liveness | `/livez` | the process stops answering HTTP; never because of a database, a model provider, or a drain | every 30s, 5s timeout, 3 failures |

The readiness timeout is above `/readyz`'s own 5s per-check limit: under this
backend the sandbox check calls the apiserver, and at the kubelet's 1s default
a slow apiserver would fail the probe although `/readyz` reports ready.

The two database checks each ping over a connection of its own, outside the
stores' pools (25 connections each by default), so a busy box whose pools are
fully checked out still passes readiness; a database that stops answering, or
refuses connections, fails it. That holds one extra idle connection per store
open to Postgres, replaced on the store pool's own lifetime
(`FLEET_*_DB_MAX_CONN_LIFETIME`), so a rotated password or a revoked login
fails the check within that time as it fails the stores. Behind a PgBouncer in
transaction mode the check's connection is a client connection that still
needs a server connection for each ping, so when PgBouncer's server pool is
the bottleneck the ping queues there and readiness can fail on a busy box
after all. Six failed probes in a row, a minute, take the pod out of the
Service, which rides out a managed database's failover or a network blip
without dropping the only replica.

`/readyz` therefore does not report pool saturation. Watch it on the pool
metrics instead: `fleet_db_pool_saturated{db}` (1 while every connection is
checked out) and `fleet_db_pool_wait_total` /
`fleet_db_pool_wait_duration_seconds` (requests that waited for one), on the
orchestrator port's `/metrics`, which needs the admin API key (`X-API-Key`; see
the Grafana row under Day-2 operations).

None of the probes uses `/healthz`. It answers `503` while any model's circuit
breaker is open (five provider errors in five minutes), which a provider
incident or a delisted model a recurring task keeps calling produces while runs
fall back to another model and chat keeps working; and it does not check the
databases. Earlier versions of the chart probed it, so one failing model could
take the install offline.

To monitor from outside the pod, point at the Service's `chat` port
(`<release>.<namespace>.svc:8080`): `/healthz` to be alerted to a degraded
model, `/readyz` for the control plane itself. Never use the Ingress host: the
Ingress routes to the web port, where the web UI answers `/healthz`, `/livez`
and `/readyz`, so a monitor there never alerts. The full endpoint list is in
[OPERATORS.md](OPERATORS.md#health-endpoints--which-one-answers-what).

## Day-2 operations

The systemd timers and host scripts (`bootstrap.sh`, `fleet update`,
`scripts/doctor.sh`, `fleet timers install`) are single-box tooling and do not
apply here ([TIMERS.md](TIMERS.md)). Their cluster equivalents:

| Single-box | Kubernetes |
| --- | --- |
| `fleet update` | verify the new release's images (`cosign verify`, above), then `helm upgrade --set image.tag=<new tag>` (or install that release's chart) — a bundle image is rebuilt `FROM` the new tag first; rollback is `helm rollback` — but **not past a release that shipped a database migration** on its own: the chart has no migration job or hook, the pod migrates on start, and an older image refuses a database holding a version it does not ship, so it crash-loops. Scale the Deployment to 0, run `fleet migrate down --to <the older release's newest version>` with the *newer* image against the same database and secret, then `helm rollback` ([RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md#roll-back)); the single-box `fleet release install` does this itself, Helm does not. The client bundle is not checked first or put back either ([ADR-0140](adr/0140-an-update-checks-the-client-bundle-first.md) is the single box's): baked into the image it returns with `helm rollback`, on a volume it does not; ask a new image before the upgrade with `fleet validate-config --boot-bundle --bundle-path <dir>` (strategy Recreate = a brief restart; in-flight turns drain per `FLEET_SHUTDOWN_GRACE_SECONDS`, **bounded by the pod's `terminationGracePeriodSeconds`** — the chart sets 330s; raise both together for long turns, because raising only the fleet knob does nothing) |
| `fleet-backup.timer` | a CronJob running `fleet backup --db=all --prune` — or skip it entirely by using managed-database backups (RDS/Cloud SQL snapshots), the recommended posture |
| `fleet-maintenance.timer` | **nothing to schedule.** `fleet cleanup` prunes dangling *podman* image layers and Go build caches; a control-plane pod has neither, so the job would print two disk lines and exit. Node-local image GC is the kubelet's job. fleet's own hourly maintenance loop (reclamation, disk backpressure, stuck-task backstops — [MAINTENANCE.md](MAINTENANCE.md)) runs **inside** the control plane on both paths |
| journald | `kubectl logs` / your log stack; set `FLEET_LOG_FILE` only if you also mount somewhere rotatable |
| Grafana node dashboards | scrape the control plane's `/metrics` (orchestrator port). NOTE it is **admin-API-key gated** (`X-API-Key`) — cost/token data must not be public — and stock Prometheus cannot send custom headers, so use a scraper that can (Grafana Alloy, vmagent) or a small header-injecting sidecar. Sandbox pods are ordinary pods your cluster metrics already see |

Backup CronJob, only needed when you want `fleet backup`'s application-level
dumps alongside (or instead of) managed-database snapshots. Four things about
it are easy to get wrong, and all four are in the manifest below:

- **`pg_dump` must be in the image, and no older than the server.** `fleet
  backup` shells out to `pg_dump -Fc` and verifies with `pg_restore --list`. The
  published control-plane image carries the PostgreSQL client.
- **`--out` defaults to `FLEET_BACKUP_DIR`, else the working directory.** That
  is `/var/lib/fleet` in the published image; mount the claim anywhere else and
  the dumps land in the container's writable layer and vanish with the pod. Set
  it explicitly.
- **Map `DATABASE_URL` from the key that holds it.** With
  `postgres.enabled=true` the URL is under the key `url` in the chart-generated
  `<release>-postgres` Secret, so an `envFrom` of that Secret sets a variable
  named `url`, which fleet does not read. With a managed database, drop that
  entry: `DATABASE_URL` is in your `fleet-secrets`.
- **The pod needs `fsGroup: 1000`** to write to the claim: the image runs as
  uid 1000.

The job gets its own claim because `fleet-data` is ReadWriteOnce and already
mounted by the Deployment, so on most CSI drivers a job sharing it only
schedules onto the same node.

```yaml
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: fleet-backups, namespace: fleet}
spec:
  accessModes: [ReadWriteOnce]
  resources: {requests: {storage: 10Gi}}
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: fleet-backup, namespace: fleet}
spec:
  schedule: "0 2 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: Never
          securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000}
          containers:
            - name: backup
              # The release the control plane runs.
              image: ghcr.io/elcanotek/fleet:v2026.11.07.3
              args: ["backup", "--db=all", "--prune"]
              env:
                - name: FLEET_BACKUP_DIR
                  value: /var/lib/fleet/backups
                # Where the database URL is when postgres.enabled=true.
                - name: DATABASE_URL
                  valueFrom: {secretKeyRef: {name: fleet-postgres, key: url}}
              envFrom:
                - secretRef: {name: fleet-secrets}
              volumeMounts: [{name: data, mountPath: /var/lib/fleet}]
          volumes:
            - name: data
              persistentVolumeClaim: {claimName: fleet-backups}
```

## Bundle docs inside a sandbox pod

A bundle's `protocols/`, `personas/` and `system_prompts/` are how a
protocol-driven deployment works at all: the system prompt lists them by
relative path and the agent reads them on demand. Under podman fleet
bind-mounts each read-only at its own absolute path and symlinks them into the
per-conversation workspace, so `protocols/foo.yaml` resolves for `view_file`,
`bash` and `run_python` alike. (Skills are the fourth such root and take a
different route on this backend — see
[Skills inside a sandbox pod](#skills-inside-a-sandbox-pod) below.)

A sandbox pod mounts only the workspace claim. There is no host filesystem to
bind from, so by default fleet drops those roots — and because the fileop path
anchor only trusts roots that are actually mounted, `view_file
protocols/foo.yaml` is *refused* (`fileop root is not inside a sandbox bind
mount`) rather than attempted. The workspace symlinks still point at the
bundle's absolute paths, so `bash`/`run_python` reads fail too, as not-found.

The exception is a read-only root that lives *inside* the claim: the shared
file library's staged tree (`<workspace>/shared`,
[SHARED-FILES.md](SHARED-FILES.md)) and the staged skills tree
(`<workspace>/skills`, below), as well as the scheduled tasks' MCP run dirs
(`<workspace>/mcp-runs`, [MCP-BUNDLE-ENV.md](MCP-BUNDLE-ENV.md)), reach every pod by construction, and the pod
spec re-mounts each subPath of the same claim read-only, so they are
readable — and only readable — with no image rebuild and no host bind.

The fix is the sandbox image. Build it with the bundle's doc dirs baked in at
the **same absolute paths** the control plane uses (`FLEET_CLIENT_CONFIG_DIR`),
then declare it:

```yaml
sandbox:
  kubernetes:
    bundleDocsInImage: true      # chart values → FLEET_SANDBOX_K8S_BUNDLE_DOCS_IN_IMAGE
```

```dockerfile
# derived sandbox image; the bundle's doc dirs at the SAME absolute paths the
# control plane reads them from (its FLEET_CLIENT_CONFIG_DIR).
FROM REGISTRY/fleet-sandbox:v1
USER root
# One COPY per directory, on purpose: a multi-source COPY copies each source's
# CONTENTS into the destination, which would merge all four into one flat dir —
# and the paths have to match the control plane's exactly for the anchors to
# resolve.
COPY protocols/       /opt/fleet/client/protocols/
COPY personas/        /opt/fleet/client/personas/
COPY system_prompts/  /opt/fleet/client/system_prompts/
# NOT skills/: fleet stages the skills tree into the workspace claim itself
# (see "Skills inside a sandbox pod"); a baked copy would never be read.
RUN chown -R 0:0 /opt/fleet/client && chmod -R a-w,a+rX /opt/fleet/client
USER 1000
```

With the declaration, the anchors for those roots stay valid, so the file tools
read them out of the pod's image layer and the symlinked relative paths work
for bash and python. Four things to be honest about:

- **It is a declaration, not a probe.** fleet cannot inspect an image's
  contents. It also cannot widen anything: the flag only re-admits *read-only*
  anchors for roots the operator already configured, and the read still runs
  inside the sandbox. A wrong declaration surfaces as a not-found read.
- **Only the bundle's own doc dirs are covered.** Any other host root in the
  mount list lives in control-plane state no image can contain; those stay
  dropped, with a log line each. Chat attachments were once such an entry and
  are no longer in the list at all: on **both** backends the chat server copies
  each validated non-image attachment into the sending conversation's workspace
  directory (`<workspace>/<convID>/attachments/`) — inside the claim every pod
  mounts — and the prompt block advertises the staged path, so
  `view_file`/`bash` reads work with the uploads root mounted nowhere
  ([ATTACHMENT-SCOPING.md](ATTACHMENT-SCOPING.md),
  [ADR-0058](adr/0058-per-conversation-attachment-scoping.md)). (Image
  attachments reach the model host-side as vision input on both backends and
  need no staging.)
- **Skills are not this flag's business.** The skills tree reaches pods by
  staging (below), declared or not; `bundle_docs_in_image` vouches only for
  the three roots above.
- **The baked copy is a snapshot.** Build and roll the control-plane and
  sandbox images from the same bundle commit, or the agent reads one release's
  protocols while the control plane runs another's. Nothing enforces this.

Boot logs the drop/keep decision for these roots: with the declaration it names
each root it kept and each it will not vouch for; undeclared it logs a count.
`kubectl logs deploy/fleet | grep 'kubernetes backend'` catches all of those
lines, plus the skills staging line below.

## Skills inside a sandbox pod

Skills take a different route, because the tree an agent reads is not a
bundle directory: it is **assembled at boot** from fleet's built-in pack
(embedded in the binary), every Agent Plugin's `skills/`
([AGENT-PLUGINS.md](AGENT-PLUGINS.md)) and the bundle's own `skills/`, into a
merged tree under the control plane's data dir. No sandbox image can carry
that — its path is hash-derived, it is rebuilt every boot, and two of its
sources are not files in the bundle checkout.

So on this backend fleet **stages the complete tree into the workspace
claim** at boot, before the pod pool spawns: `<workspace root>/skills`. Every
sandbox pod re-mounts that subPath of the claim read-only (the same mechanism
as the shared library), the fileop anchor resolves reads under it and refuses
writes, and the per-conversation `skills` symlink points at it, so
`skills/<name>/SKILL.md`, reference files and bundled scripts all resolve for
`view_file`, `bash` and `run_python` — built-in pack, plugin skills and bundle
skills alike. The tree is resynced from its sources on every roster read, so a
skill edit in the bundle is live in pods without an image rebuild. Design and
the tamper-resistance argument (the claim is writable until the read-only
mount exists, so staging never adopts a planted entry and never writes through
one): [ADR-0055](adr/0055-kubernetes-skills-staged-into-the-workspace-claim.md).

What this means for a bundle:

- **Do not `COPY skills/` into the sandbox image** and do not expect
  `bundle_docs_in_image` to cover skills; neither is consulted for them.
- **`skills_builtin: false` is a taste decision, not a kubernetes one.** A
  cluster bundle inherits the pack like every other bundle.
- **The control plane must be able to create `<workspace root>/skills`** —
  the same requirement the shared library already imposes (uid 1000, `fsGroup`
  honored). If staging fails, boot continues and the log says
  `warning: stage skills for the kubernetes sandbox backend — skills stay unreadable inside sandbox pods` (with the `err`); skills are
  then rostered but unreadable in pods (the pre-ADR-0055 posture), and the
  pool build logs the consequence by name.
- **Bytes exist twice** (bundle in the control-plane image, staged copy in the
  claim), as for the shared library — small, and the staged copy is a derived
  cache rebuilt at every boot.

A healthy boot logs one line:

```
{"level":"INFO","msg":"sandbox: kubernetes backend — skills tree (built-in pack + plugin skills + bundle skills/) staged inside the workspace claim; every sandbox pod mounts it read-only, no image bake needed","staged":"/var/lib/fleet/workspace/skills"}
```

## Provider notes

- **EKS**: EFS (via the EFS CSI driver) is the standard RWX workspace class;
  ECR for both images (node-role pull, no secret needed); enable the VPC CNI
  network-policy agent or run Calico/Cilium so the deny-all policy is
  enforced; ALB via the AWS Load Balancer Controller for `ingress`. RDS for
  Postgres. Kata needs a bare-metal (`*.metal`) node group for `/dev/kvm`.
- **GKE**: Filestore CSI for RWX; Dataplane V2 enforces NetworkPolicy natively;
  Artifact Registry with Workload Identity; Cloud SQL.
- **AKS**: Azure Files (NFS) for RWX; enable Azure Network Policy or Cilium;
  ACR with the kubelet identity; Azure Database for PostgreSQL.
- **Bare metal / on-prem**: any NFS/CephFS class for RWX; Calico or Cilium for
  policy; your own registry.

## Configuration reference

Every environment variable — with its default, and which chart value sets it
— is in [CONFIGURATION.md](CONFIGURATION.md); anything the chart does not set
goes in `config.env` (or, for a secret, `config.existingSecret`). The chart's
`values.schema.json` describes every known `config.env` key, generated from
the same registry. This table adds what that page does not: the bundle
manifest field each sandbox knob mirrors.

Every knob can come from env (the chart sets these) or the bundle manifest's
`sandbox:` block (env wins, field by field). `fleet serve`, `fleet task run`
and `fleet validate-config` resolve them the same way:

| Env | Manifest | Meaning |
| --- | --- | --- |
| `FLEET_SANDBOX_BACKEND` | `sandbox.backend` | `podman` (default) or `kubernetes` |
| `FLEET_SANDBOX_K8S_NAMESPACE` | `sandbox.kubernetes.namespace` | sandbox pod namespace (default: the control plane's own, else `fleet-sandboxes`) |
| `FLEET_SANDBOX_K8S_WORKSPACE_CLAIM` | `…workspace_claim` | **required** — the shared RWX PVC name |
| `FLEET_SANDBOX_K8S_SERVICE_ACCOUNT` | `…service_account` | identity stamped on sandbox pods (no token is mounted) |
| `FLEET_SANDBOX_K8S_IMAGE_PULL_SECRET` | `…image_pull_secret` | pull secret for the sandbox image |
| `FLEET_SANDBOX_K8S_RUNTIME_CLASS` | `…runtime_class` | hypervisor isolation (kata); preflighted |
| `FLEET_SANDBOX_K8S_SECCOMP_PROFILE` | `…seccomp_profile` | node-local Localhost seccomp profile; empty = RuntimeDefault |
| `FLEET_SANDBOX_K8S_KUBECONFIG` | `…kubeconfig` | out-of-cluster auth (token / client-cert kubeconfigs only); empty = in-cluster |
| `FLEET_SANDBOX_K8S_NETWORK_POLICY` | `…network_policy` | deny-all policy name the preflight requires (default `fleet-sandbox-deny-all`) |
| `FLEET_SANDBOX_K8S_OPEN_EGRESS_POLICY` | `…open_egress_policy` | open-egress policy name the preflight requires when the default network mode is `open` (default `fleet-sandbox-open-egress`; [below](#honest-scope--what-the-kubernetes-backend-does-differently)) |
| `FLEET_SANDBOX_K8S_BUNDLE_DOCS_IN_IMAGE` | `…bundle_docs_in_image` | the sandbox image carries the bundle's `protocols/`, `personas/` and `system_prompts/` at the same absolute paths — keeps their fileop read anchors valid in a pod ([above](#bundle-docs-inside-a-sandbox-pod)); skills need no declaration (staged into the claim); a non-boolean refuses to boot |
| `FLEET_SANDBOX_K8S_NODE_SELECTOR` | `…node_selector` | pin sandbox pods to a dedicated runner pool — env form `"pool=sandboxes,arch=amd64"`, manifest form a map; a malformed value refuses to boot |
| `FLEET_SANDBOX_K8S_TOLERATIONS` | `…tolerations` | tolerations for a tainted runner pool — env form a JSON array of `{key,operator,value,effect}`, manifest form a YAML list |

The shared sandbox knobs apply to both backends: `FLEET_SANDBOX_IMAGE`,
`FLEET_SANDBOX_MEMORY` / `_CPUS` (converted to pod resource limits),
`FLEET_SANDBOX_DISK_GB` (the pod's ephemeral-storage limit),
`FLEET_SANDBOX_WARM_SIZE` / `_WARM_TTL` (the warm pool holds pre-started
pods), and the python REPL knobs.

## Troubleshooting

- **Boot fails with "kubernetes sandbox preflight"** — the message names the
  exact missing piece (RBAC verb, claim, NetworkPolicy, RuntimeClass). The
  chart's `fleet-runner` Role carries every needed verb; if you wrote your own
  RBAC, diff it against `deploy/helm/fleet/templates/rbac.yaml`.
- **The control-plane pod stays `Pending`** — `kubectl -n fleet describe pod`
  names the reason. `persistentvolumeclaim "…" not found` means
  `workspace.claimName` or `data.claimName` names a claim that does not exist:
  the control plane mounts both, so Kubernetes stops it before fleet's own
  preflight can run.
- **The pod runs but is not Ready** — its readiness probe asks `/readyz`, whose
  body names the failing check (`chat_db`, `sched_db`, or `draining`):
  `kubectl -n fleet port-forward deploy/fleet 8080:8080`, then
  `curl -s localhost:8080/readyz`.
- **First turn fails with `ErrImagePull` / `ImagePullBackOff`** — the sandbox
  image ref isn't pullable *from the nodes* (fleet fails the pod fast with the
  kubelet's reason instead of burning the start timeout). Check the ref and
  `sandbox.kubernetes.imagePullSecret`.
- **`sandbox pod … not ready before start timeout`** — usually scheduling
  (no node fits the sandbox requests) or a slow first pull; `kubectl describe
  pod fleet-sandbox-…` shows which.
- **A sandbox pod outlived its turn without a crash** — its delete failed while
  the apiserver was unreachable (a managed control-plane upgrade, a network
  blip, a throttled burst). fleet retries that delete in the background and
  logs `reclaimed sandbox pod … on retry` when it lands, so no action is
  needed. The boot sweep cannot help here — it deliberately skips pods carrying
  the running incarnation's own label — so if you see `gave up deleting sandbox
  pod …` the retry budget (~30 minutes) ran out, and that pod holds its
  Guaranteed reservation until the next control-plane restart. Delete it by
  hand if you need the capacity sooner.
- **Workspace files owned by the wrong uid** — the claim's storage class must
  honor `fsGroup` (1000) or be provisioned world-writable at the root; both
  the control plane and sandbox pods run uid/gid 1000.
- **A sealed turn can still reach the network** — your CNI is not enforcing
  NetworkPolicy (checklist item 3). The policy *object* existing is not
  enforcement.
- **A turn died with `bridge closed unexpectedly` or a bash exec error** — the
  error names the cluster's reason when there is one: `the sandbox pod failed:
  Evicted — …` (a kubelet eviction, usually ephemeral storage or an `emptyDir`
  `sizeLimit`), `the sandbox container OOMKilled, exit code 137`, or `the
  sandbox pod is gone`. No such clause means the pod was still healthy and the
  bridge process itself died — check the bridge stderr the error carries.
- **Turn cancelled but you want proof nothing survived** — cancellation
  deletes the pod with zero grace; `kubectl get pods -l
  app.kubernetes.io/name=fleet-sandbox` should not show the pod after the
  cancel completes. A pod that lingers past a crash is reclaimed by the
  boot-time orphan sweep on the next control-plane start — whether the crash
  replaced the pod or kubelet restarted the container inside it, both count as
  a new incarnation. The sweep logs `startup: pruned N orphaned sandbox
  pod(s)`; if pods from before a restart are still `Running` and no such line
  appears, they are stranded and hold their full Guaranteed reservation.

## Honest scope — what the kubernetes backend does differently

Recorded here so nobody discovers them in production:

- **Egress sealing is delegated.** Podman's `--network=none` is a kernel
  namespace with no interface; the k8s equivalent is a label
  (`fleet.elcanotek.com/egress=none`) matched by a deny-all NetworkPolicy.
  fleet verifies the object exists — it cannot verify the CNI enforces it.
- **`FLEET_DEFAULT_NETWORK_MODE=allowlisted` is refused** at boot: the
  host-side egress proxy (ADR-0012) is unreachable from pods. Use `lockdown`
  or `open` + NetworkPolicy shaping.
- **No per-pod pids limit.** `FLEET_SANDBOX_PIDS` has no Pod-spec equivalent,
  so setting it **refuses to boot** rather than reading as a process ceiling it
  cannot impose — `fleet validate-config` reports it too, before the upgrade.
  A per-task `fleet sched task set-limits --pids N` is accepted (the value is
  portable, and the same task may run on a podman deployment) but ignored here,
  with one log line per process saying so; the memory and CPU limits from that
  same command do apply. Runaway process counts are bounded by pod memory/CPU
  limits and by the kubelet's `podPidsLimit` if you configure it on the sandbox
  nodes; most distros leave it unset.
- **A bundle's Python MCP servers run in the control-plane pod.** The broker
  spawns them host-side, which on this path means inside the control plane — so
  that image needs `python3` and your bundle's `mcp/requirements.txt`. The
  generic bundle ships no servers, so the walkthrough's image works until you
  substitute a real bundle, and then the servers fail at spawn with a
  per-server error in the log rather than a boot failure.
- **The built-in browser tools are expected to fail in the control-plane
  pod.** The image ships chromium-headless, but fleet launches Chromium with
  its own sandbox on, and the chart's container security context (all
  capabilities dropped, `RuntimeDefault` seccomp) is expected to stop that
  sandbox from starting. In a podman container with the same settings the sandbox's
  `chroot(2)` is refused for lack of `CAP_SYS_CHROOT` and the launch exits at
  startup; this was checked with podman, not on a cluster, and the refused
  call may differ by runtime. Expect connector studio's browser probes, the
  Co-Pilot live view, `playwright_browser` and saved `playwright` connectors
  to return a launch error; see [CONNECTOR-BUILDER.md](CONNECTOR-BUILDER.md) §2.
- **No per-sandbox resource telemetry (#263).** `podman stats` has no
  in-process counterpart here; task resource summaries are absent. Use your
  cluster's metrics stack on the `fleet-sandbox` pods.
- **The bundled seccomp profile does not apply, and `RuntimeDefault` is
  weaker.** fleet's bundled profile is a default-*deny* allowlist that blocks
  `ptrace`, `process_vm_readv`, `io_uring_setup`, `userfaultfd`,
  `perf_event_open`, `keyctl`, `bpf`, `personality` and `unshare` (#219).
  `RuntimeDefault` is a default-*allow* denylist that permits several of those.
  To match podman's posture, install `internal/sandbox/seccomp-default.json` on
  the sandbox nodes' kubelet seccomp root and point
  `FLEET_SANDBOX_K8S_SECCOMP_PROFILE` at it. Setting the podman
  `FLEET_SANDBOX_SECCOMP_PROFILE` under this backend refuses to boot rather
  than being silently ignored.
- **Supporting-doc bind mounts don't apply** — the podman backend bind-mounts
  persona/protocol dirs same-path into containers; a pod only mounts the
  workspace claim. Bake them into the sandbox image and declare it
  (`sandbox.kubernetes.bundle_docs_in_image`) to get the reads back; see
  [Bundle docs inside a sandbox pod](#bundle-docs-inside-a-sandbox-pod).
  Undeclared, in-sandbox reads of those paths do not resolve at all. Skills
  are the exception: their tree is staged into the claim and works without
  either ([Skills inside a sandbox pod](#skills-inside-a-sandbox-pod)).
- **Disk quota is per-pod ephemeral storage**, which caps the writable layer
  and the scratch emptyDirs. The workspace claim sits outside it — and unlike
  podman there is *no* per-file cap either: podman always applies
  `--ulimit fsize`, and that reaches its workspace bind mount, where a pod has
  no equivalent. One runaway write can fill the shared RWX volume. Size the
  claim and monitor it. Note too that exceeding the ephemeral-storage limit
  **evicts the pod** mid-turn, where podman would return `ENOSPC` to the
  process.
- **Warm-pool pods hold cluster resources while parked.** Sandbox pods set
  requests *equal to* limits (Guaranteed QoS), so a parked warm pod reserves
  its full CPU, memory and ephemeral-storage allocation before any turn runs.
  Do the arithmetic: the reservation is
  `warmSize × (sandbox.cpus, sandbox.memory, sandbox.diskGB)`, and it must be
  schedulable on the runner pool on top of peak concurrency. With `warmSize`
  unset, fleet derives the depth from `FLEET_MAX_CONCURRENT_AGENTS`, clamped
  to 2..8 — so eight concurrent agents parks eight pods. Set it explicitly to
  pin the depth; `warmSize: 0` means **no warm pool** (every turn then pays a
  cold pod start).

- **An open sandbox pod is a full citizen of the cluster network — so boot
  requires a policy for it.** Podman's non-lockdown default is rootless
  pasta/slirp4netns with no host-loopback: outbound-only, and structurally
  unable to reach the fleet process itself. A pod has no such limit: nothing
  selects an `egress=open` sandbox unless a NetworkPolicy does, and then
  model-authored code can reach the fleet Service, the in-cluster Postgres, the
  apiserver, and the node's cloud metadata endpoint at `169.254.169.254` —
  which hands out the node's IAM credentials.

  With `FLEET_DEFAULT_NETWORK_MODE=open`, the boot preflight therefore requires
  the open-egress NetworkPolicy object (`fleet-sandbox-open-egress`, or
  `FLEET_SANDBOX_K8S_OPEN_EGRESS_POLICY` / the manifest's
  `open_egress_policy`) exactly as it requires the deny-all one, and aborts
  with the three ways forward named. Enable it with
  `networkPolicies.openEgress.create=true`; the chart's `blockedCIDRs` default
  covers the metadata range **and** the private ranges, because that is where
  the fleet Service, the database and the apiserver actually live on nearly
  every cluster. Trim that list only for ranges you have decided a sandbox may
  reach.

  If your cluster shapes this egress with policy fleet cannot see — a
  CiliumNetworkPolicy, a Calico GlobalNetworkPolicy, a service mesh, a
  namespace default-deny — set `FLEET_SANDBOX_K8S_OPEN_EGRESS_ACKNOWLEDGED=true`
  (chart: `networkPolicies.openEgress.acknowledgeUnrestricted`). It waives the
  requirement and logs a warning on every boot: fleet is telling you it cannot
  verify what you have asserted.

  The deny-all policy stays required in **every** mode — a scheduled run with
  networking off gets a sealed sandbox even on an open deployment.

- **A sealed sandbox's network calls hang rather than failing fast.** Podman
  lockdown is `--network=none`: no interface, so a connect fails instantly with
  `ENETUNREACH`. A deny-all NetworkPolicy *drops* packets instead, so a DNS
  lookup or TCP connect in a sealed turn blocks until it times out, spending
  the turn's budget instead of erroring immediately.

- **No PID-1 reaper.** Podman runs the sandbox under `--init` so that a
  SIGKILLed python kernel's zombie is reaped (#213). A pod's PID 1 is
  `sleep infinity`, which reaps nothing, so a long persistent-REPL conversation
  accumulates zombies for the pod's lifetime — bounded only by the node's
  `podPidsLimit`, not by fleet.

- **The sealed-egress NetworkPolicy is verified by name only.** The preflight
  proves an object with that name exists in the namespace; it does not yet
  decode it to confirm the selector matches sandbox pods, that `policyTypes`
  includes `Egress`, or that the rule list is empty. A policy with the right
  name and the wrong shape passes boot. Use the chart's policy, or diff yours
  against `deploy/helm/fleet/templates/networkpolicy.yaml`.

- **The pod start budget is a fixed 2 minutes** and has no knob. A cold node
  pulling a ~1.3 GB sandbox image can exceed it; pre-pull onto runner nodes
  rather than letting the first turn pay for it.

- **The bridge and file-op helper scripts live in a sandbox-writable
  `emptyDir`.** Podman passes the file-op helper inline and bind-mounts the
  bridge read-only, so neither can be altered by the code they contain. Here a
  `bash` call can rewrite them and change what later file-tool calls report
  upward. It grants no access `bash` lacks — the workspace claim is already
  mounted — but it does mean file-tool *results* are not tamper-evident.
- **kind e2e is a documented walkthrough, not a CI job.** CI lints and
  template-renders the chart (`helm` job) and unit-tests the backend against a
  fake apiserver (including exec streaming and the poison path); it does not
  stand up a cluster. The opt-in `TestKubernetesLiveSandbox` suite covers the
  real thing — exec upgrades, PVC bytes, and CNI-enforced egress — against a
  disposable cluster you provide; see
  [`KUBERNETES-LIVE-TEST.md`](KUBERNETES-LIVE-TEST.md).
