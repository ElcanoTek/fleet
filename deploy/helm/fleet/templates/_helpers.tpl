{{/* Chart name + fullname, standard helpers. */}}
{{- define "fleet.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" -}}
{{- end -}}

{{- define "fleet.fullname" -}}
{{- if .Values.fullnameOverride -}}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" -}}
{{- else -}}
{{- printf "%s" .Release.Name | trunc 63 | trimSuffix "-" -}}
{{- end -}}
{{- end -}}

{{- define "fleet.labels" -}}
app.kubernetes.io/name: {{ include "fleet.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
helm.sh/chart: {{ printf "%s-%s" .Chart.Name .Chart.Version }}
{{- end -}}

{{- define "fleet.selectorLabels" -}}
app.kubernetes.io/name: {{ include "fleet.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end -}}

{{- define "fleet.serviceAccountName" -}}
{{- if .Values.serviceAccount.create -}}
{{- default (include "fleet.fullname" .) .Values.serviceAccount.name -}}
{{- else -}}
{{- required "serviceAccount.name is required when serviceAccount.create=false" .Values.serviceAccount.name -}}
{{- end -}}
{{- end -}}

{{/* Namespace sandbox pods run in: explicit value or the release namespace. */}}
{{- define "fleet.sandboxNamespace" -}}
{{- default .Release.Namespace .Values.sandbox.kubernetes.namespace -}}
{{- end -}}

{{/* In-cluster Postgres endpoints (postgres.enabled=true only). */}}
{{- define "fleet.postgresHost" -}}
{{- printf "%s-postgres" (include "fleet.fullname" .) -}}
{{- end -}}

{{/*
The release tag both images default to (ADR-0100): image.tag when set, else
"v" + the chart's appVersion, which `make helm-package` (and release.yml, for
the chart attached to every release) stamps with the release the chart came
from. A chart installed straight from a checkout is unstamped (appVersion
0.0.0) and names no release, so it must be told which one.
*/}}
{{- define "fleet.releaseTag" -}}
{{- if .Values.image.tag -}}
{{- .Values.image.tag -}}
{{- else if and .Chart.AppVersion (ne .Chart.AppVersion "0.0.0") -}}
{{- printf "v%s" .Chart.AppVersion -}}
{{- else -}}
{{- fail "image.tag is required: this chart is unstamped (installed from a checkout, appVersion 0.0.0). Set image.tag to a release tag (vYYYY.MM.DD.N, see https://github.com/ElcanoTek/fleet/releases), or install the chart attached to that release, which defaults to its own images." -}}
{{- end -}}
{{- end -}}

{{/*
fleet.pinnedRef — an image reference from (repository, release tag, digest,
signedRepository, signedDigest):
  - digest (the operator's own pin, for whatever repository is set) →
    repository@digest;
  - else signedDigest — stamped into a release's chart by
    scripts/helm-stamp-digests.sh (release.yml): the digest that release signed
    FOR signedRepository — → repository@signedDigest, but ONLY when repository
    is signedRepository. An overridden repository (a custom image, a mirror)
    never inherits the official digest;
  - else repository:tag — not digest-pinned (NOTES.txt says so).
*/}}
{{- define "fleet.pinnedRef" -}}
{{- $repo := .repo -}}
{{- if .digest -}}
{{- include "fleet.digestRef" (list $repo .digest) -}}
{{- else if and .signedDigest (eq $repo .signedRepo) -}}
{{- include "fleet.digestRef" (list $repo .signedDigest) -}}
{{- else -}}
{{- printf "%s:%s" $repo .tag -}}
{{- end -}}
{{- end -}}

{{- define "fleet.digestRef" -}}
{{- $repo := index . 0 -}}{{- $digest := index . 1 -}}
{{- if not (regexMatch "^sha256:[0-9a-f]{64}$" $digest) -}}
{{- fail (printf "%s: digest %q is not sha256:<64 hex>" $repo $digest) -}}
{{- end -}}
{{- printf "%s@%s" $repo $digest -}}
{{- end -}}

{{/* The control-plane image: the published ghcr.io/elcanotek/fleet by default. */}}
{{- define "fleet.image" -}}
{{- $repo := required "image.repository must not be empty" .Values.image.repository -}}
{{- include "fleet.pinnedRef" (dict "repo" $repo "tag" (include "fleet.releaseTag" .) "digest" .Values.image.digest "signedRepo" .Values.image.signedRepository "signedDigest" .Values.image.signedDigest) -}}
{{- end -}}

{{/*
The sandbox image: sandbox.image verbatim when set (a client bundle's own
image), else the published sandbox repository, pinned exactly like the
control-plane image (fleet.pinnedRef): the pair release.yml built together.
*/}}
{{- define "fleet.sandboxImage" -}}
{{- if .Values.sandbox.image -}}
{{- .Values.sandbox.image -}}
{{- else -}}
{{- $repo := required "sandbox.imageRepository must not be empty when sandbox.image is unset" .Values.sandbox.imageRepository -}}
{{- include "fleet.pinnedRef" (dict "repo" $repo "tag" (include "fleet.releaseTag" .) "digest" .Values.sandbox.imageDigest "signedRepo" .Values.sandbox.signedImageRepository "signedDigest" .Values.sandbox.signedImageDigest) -}}
{{- end -}}
{{- end -}}

{{/*
fleet.unpinnedImages — the images this release deploys by a movable tag
instead of a digest, comma-separated ("" when both are digest-pinned). NOTES.txt
warns about each, and the Deployment carries them as the
fleet.elcanotek.com/unpinned-images annotation, so `kubectl describe` shows it.
*/}}
{{- define "fleet.unpinnedImages" -}}
{{- $out := list -}}
{{- range $ref := list (include "fleet.image" .) (include "fleet.sandboxImage" .) -}}
{{- if not (contains "@sha256:" $ref) -}}{{- $out = append $out $ref -}}{{- end -}}
{{- end -}}
{{- join "," $out -}}
{{- end -}}

{{/*
fleet.stripEnvQuotes — a config.env value with one pair of quotes removed
exactly as fleet's creds.StripEnvQuotes removes it: only when the first and
last characters are the same quote, and nothing else trimmed. Each check then
applies the rest of what fleet does to that key.
*/}}
{{- define "fleet.stripEnvQuotes" -}}
{{- $v := toString . -}}
{{- if and (ge (len $v) 2) (or (and (hasPrefix "\"" $v) (hasSuffix "\"" $v)) (and (hasPrefix "'" $v) (hasSuffix "'" $v))) -}}
{{- $v = substr 1 (int (sub (len $v) 1)) $v -}}
{{- end -}}
{{- $v -}}
{{- end -}}

{{/*
fleet.chartEnv — the control plane's environment as the chart sets it, a YAML
list. deployment.yaml renders it minus the names config.env also sets.
*/}}
{{- define "fleet.chartEnv" -}}
# Listeners bind all pod interfaces; the Service/Ingress is the
# exposure boundary (the single-box default is loopback + Caddy).
- name: FLEET_SERVER_ADDR
  value: "0.0.0.0:8080"
- name: FLEET_WEB_ADDR
  value: "0.0.0.0:3000"
- name: FLEET_ORCHESTRATOR_ADDR
  value: "0.0.0.0:8000"
- name: FLEET_DATA_DIR
  value: {{ .Values.dataDir | quote }}
# fleet defaults EMAIL_ATTACHMENT_DIR to ./data/attachments —
# CWD-relative, and nothing derives it from FLEET_DATA_DIR. The
# image has no WORKDIR, so cwd is /, and boot fails creating
# /data/attachments/uploads as uid 1000 BEFORE the sandbox
# preflight ever runs. deploy/fleet.service solves the same trap by
# anchoring the CWD; a pod spec says it directly.
- name: EMAIL_ATTACHMENT_DIR
  value: "{{ .Values.dataDir }}/attachments"
# Cluster identity for the sandbox-pod orphan sweep. The UID
# anchors this pod and the release name marks the owner, so a
# restarted control plane can tell its predecessor's leaked pods
# from a co-tenant release's live ones. fleet pairs the UID with a
# per-process boot nonce, because kubelet restarts a crashed
# container in place and the UID alone would not change. Without
# these fleet falls back to a pid heuristic that is meaningless
# across containers.
- name: FLEET_POD_UID
  valueFrom:
    fieldRef:
      fieldPath: metadata.uid
- name: FLEET_OWNER_ID
  valueFrom:
    fieldRef:
      fieldPath: metadata.labels['app.kubernetes.io/instance']
- name: FLEET_WORKSPACE_ROOT
  value: {{ .Values.workspaceRoot | quote }}
# ── sandbox backend (#989) ──
- name: FLEET_SANDBOX_BACKEND
  value: {{ .Values.sandbox.backend | quote }}
- name: FLEET_SANDBOX_IMAGE
  value: {{ include "fleet.sandboxImage" . | quote }}
- name: FLEET_SANDBOX_K8S_NAMESPACE
  value: {{ include "fleet.sandboxNamespace" . | quote }}
- name: FLEET_SANDBOX_K8S_WORKSPACE_CLAIM
  value: {{ .Values.workspace.claimName | quote }}
- name: FLEET_SANDBOX_K8S_NETWORK_POLICY
  value: {{ .Values.networkPolicies.denyAll.name | quote }}
- name: FLEET_SANDBOX_K8S_OPEN_EGRESS_POLICY
  value: {{ .Values.networkPolicies.openEgress.name | quote }}
{{- if .Values.networkPolicies.openEgress.acknowledgeUnrestricted }}
- name: FLEET_SANDBOX_K8S_OPEN_EGRESS_ACKNOWLEDGED
  value: "true"
{{- end }}
{{- $podSA := .Values.sandbox.kubernetes.podServiceAccount }}
{{- if and $podSA.name (or $podSA.create $podSA.external) }}
# Only stamped when the SA will actually exist. create=false without
# external=true used to still set this, and every pod create then
# failed with `serviceaccount "fleet-sandbox" not found` — after a
# green preflight, which never checks the SA.
- name: FLEET_SANDBOX_K8S_SERVICE_ACCOUNT
  value: {{ $podSA.name | quote }}
{{- end }}
{{- with .Values.sandbox.kubernetes.imagePullSecret }}
- name: FLEET_SANDBOX_K8S_IMAGE_PULL_SECRET
  value: {{ . | quote }}
{{- end }}
{{- with .Values.sandbox.kubernetes.runtimeClass }}
- name: FLEET_SANDBOX_K8S_RUNTIME_CLASS
  value: {{ . | quote }}
{{- end }}
{{- with .Values.sandbox.kubernetes.seccompProfile }}
- name: FLEET_SANDBOX_K8S_SECCOMP_PROFILE
  value: {{ . | quote }}
{{- end }}
{{- if .Values.sandbox.kubernetes.bundleDocsInImage }}
- name: FLEET_SANDBOX_K8S_BUNDLE_DOCS_IN_IMAGE
  value: "true"
{{- end }}
{{- with .Values.sandbox.kubernetes.nodeSelector }}
- name: FLEET_SANDBOX_K8S_NODE_SELECTOR
  {{- /* %v, not %s: a label value written unquoted in YAML arrives
         here as a bool or a number (fleet-runner: true), and %s
         renders those as Go's error text — literally
         "fleet-runner=%!s(bool=true)", which the apiserver then
         rejects on every single sandbox pod. %v prints what the
         operator meant, and Kubernetes label values are strings
         anyway. */}}
  value: {{ $pairs := list }}{{- range $k, $v := . }}{{- $pairs = append $pairs (printf "%s=%v" $k $v) }}{{- end }}{{ join "," $pairs | quote }}
{{- end }}
{{- with .Values.sandbox.kubernetes.tolerations }}
- name: FLEET_SANDBOX_K8S_TOLERATIONS
  value: {{ toJson . | quote }}
{{- end }}
- name: FLEET_SANDBOX_MEMORY
  value: {{ .Values.sandbox.memory | quote }}
- name: FLEET_SANDBOX_CPUS
  value: {{ .Values.sandbox.cpus | quote }}
- name: FLEET_SANDBOX_DISK_GB
  value: {{ .Values.sandbox.diskGB | quote }}
{{- /* null means "let the engine derive"; 0 is a real value (no
     warm pool), so the gate is set-ness, not positivity (#1264). */}}
{{- if not (kindIs "invalid" .Values.sandbox.warmSize) }}
- name: FLEET_SANDBOX_WARM_SIZE
  value: {{ .Values.sandbox.warmSize | int | quote }}
{{- end }}
{{- if .Values.postgres.enabled }}
- name: DATABASE_URL
  valueFrom:
    secretKeyRef:
      name: {{ include "fleet.fullname" . }}-postgres
      key: url
{{- end }}
{{- end -}}
