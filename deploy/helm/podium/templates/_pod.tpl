{{/*
Pod-spec pieces the registry Deployment and the migrate Job share. The Job runs
`podium-server sign-stored-rows` against the same store, object store, and
signing key the Deployment serves from, so both pods take their image,
configuration environment, Secret references, and mounts from these defines
rather than from two copies that could drift apart.
*/}}

{{/*
Render guards. deployment.yaml and migrate-job.yaml both include this, and every
guard fails the render before anything reaches the cluster.

Every guard reads values only, so helm template and a GitOps controller refuse
what helm upgrade refuses, and rendering needs no cluster permission. The
guards stop at the first fail, so their order sets which refusal a render with
several problems reports.

No guard stands between a serving render and an unmigrated store. In either
signing mode, a registry pod over a store that holds manifest rows and no §13.4
completion record exits at start, and it rewrites no manifest row, signs no
row, and records no completion. Its log names sign-stored-rows. A registry pod
over a store that still needs a key migration exits at start with
config.layer_keys_migration_required and writes nothing; its log names
podium-server layer-keys migrate, which the layer-keys mode runs.

Spec: §13.4
*/}}
{{- define "podium.validate" -}}
{{- if and (eq .Values.config.objectStore.type "filesystem") (not .Values.objects.enabled) }}
{{- fail "config.objectStore.type=filesystem requires objects.enabled=true: the object root would otherwise land on the read-only container root filesystem, where the registry logs one warning, disables the object store, and still reports ready" }}
{{- end }}
{{- if not (has .Values.signing.mode (list "registry-key" "none")) }}
{{- fail (printf "signing.mode is %q; it takes registry-key or none" (toString .Values.signing.mode)) }}
{{- end }}
{{- $mode := toString .Values.migration.mode }}
{{- $replicas := int .Values.replicaCount }}
{{- if not (has $mode (list "disabled" "dry-run" "run" "layer-keys")) }}
{{- fail (printf "migration.mode is %q; it takes disabled, dry-run, run, or layer-keys" $mode) }}
{{- end }}
{{- $migrating := ne $mode "disabled" }}
{{- $signPass := has $mode (list "dry-run" "run") }}
{{- if and $migrating (ne $replicas 0) }}
{{- fail (printf "migration.mode=%s requires replicaCount=0, and replicaCount is %d: the migration requires every registry process stopped; follow the upgrade procedure in docs/deployment/operations/upgrade-notes.md" $mode $replicas) }}
{{- end }}
{{- if and $signPass (eq .Values.signing.mode "none") .Values.migration.includeUnsigned }}
{{- fail (printf "migration.mode=%s with signing.mode=none requires migration.includeUnsigned=false: sign-stored-rows refuses --include-unsigned with signing off (config.signature_provider_unavailable), because it signs no row" $mode) }}
{{- end }}
{{- if and $signPass (not .Values.migration.previousImage) }}
{{- fail (printf "migration.mode=%s requires migration.previousImage, the image the store's previous registry ran, such as ghcr.io/lennylabs/podium-server:v0.4.0: the v0.4.0 podium-server ignores its arguments, so a migrate Job on that image starts a v0.4.0 registry that never exits" $mode) }}
{{- end }}
{{- if and (eq $mode "layer-keys") (not .Values.migration.previousImage) }}
{{- fail "migration.mode=layer-keys requires migration.previousImage, the image the store's previous registry ran, such as ghcr.io/lennylabs/podium-server:0.7.0: the 0.7.0 podium-server treats only sign-stored-rows as a command, so a migrate Job on that image starts a 0.7.0 registry that never exits" }}
{{- end }}
{{- if and $migrating (eq (toString .Values.migration.previousImage) (include "podium.image" .)) }}
{{- fail (printf "migration.mode=%s renders the migrate Job on %s, the image migration.previousImage names as the one the store's previous registry ran; set image.repository and image.tag to this release's image" $mode (include "podium.image" .)) }}
{{- end }}
{{- if and (eq $mode "run") (regexMatch "^sha256:[0-9a-f]{64}$" (toString .Values.migration.planDigest)) }}
{{- fail "migration.planDigest holds the `sha256:` form that a dry run of an earlier release prints; run the migration.mode=dry-run step with this release's image, review its log, and set migration.planDigest to the `sha384:` value on its `dry-run: plan digest` line" }}
{{- end }}
{{- if and (eq $mode "run") (not (regexMatch "^sha384:[0-9a-f]{96}$" (toString .Values.migration.planDigest))) }}
{{- fail "migration.mode=run requires migration.planDigest, the `sha384:` value on the `dry-run: plan digest` line that ends the reviewed dry run's log; run the migration.mode=dry-run step first and review its log" }}
{{- end }}
{{- if not (include "podium.isWholeBetween" (list .Values.shutdown.drainDelaySeconds 0 3600)) }}
{{- fail (printf "shutdown.drainDelaySeconds is %v; it takes a whole number of seconds from 0 to 3600" .Values.shutdown.drainDelaySeconds) }}
{{- end }}
{{- if not (include "podium.isWholeBetween" (list .Values.shutdown.timeoutSeconds 1 3600)) }}
{{- fail (printf "shutdown.timeoutSeconds is %v; it takes a whole number of seconds from 1 to 3600" .Values.shutdown.timeoutSeconds) }}
{{- end }}
{{- range .Values.extraEnv }}
{{- if has (toString .name) (list "PODIUM_SHUTDOWN_DRAIN_DELAY" "PODIUM_SHUTDOWN_TIMEOUT") }}
{{- fail (printf "extraEnv sets %s; set shutdown.drainDelaySeconds and shutdown.timeoutSeconds instead, because the pod's terminationGracePeriodSeconds is computed from them and would not cover the stop" .name) }}
{{- end }}
{{- end }}
{{- if eq (toString .Values.strategy.type) "RollingUpdate" }}
{{- $surge := toString (dig "rollingUpdate" "maxSurge" "25%" .Values.strategy) }}
{{- $unavailable := toString (dig "rollingUpdate" "maxUnavailable" 0 .Values.strategy) }}
{{- $zero := "^0+(\\.0+)?%?$" }}
{{- if and (regexMatch $zero $surge) (regexMatch $zero $unavailable) }}
{{- fail "strategy.rollingUpdate.maxSurge and strategy.rollingUpdate.maxUnavailable are both zero: the API server refuses a Deployment that can neither add nor remove a pod during a rollout" }}
{{- end }}
{{- end }}
{{- $transportKeys := .Values.audit.transportSecret.keys | default list }}
{{- if ne (has "tls.crt" $transportKeys) (has "tls.key" $transportKeys) }}
{{- fail "audit.transportSecret.keys lists one of tls.crt and tls.key: the registry refuses startup with config.audit_sink_unavailable when only one of PODIUM_AUDIT_TLS_CERT_FILE and PODIUM_AUDIT_TLS_KEY_FILE is set, so list both or neither" }}
{{- end }}
{{- end -}}

{{/*
The directory the audit transport Secret mounts at, and the variable each of
its keys sets. The registry reads each variable as a file path (§13.12).
*/}}
{{- define "podium.auditTransportDir" -}}
/etc/podium/audit
{{- end -}}

{{- define "podium.auditTransportKeys" -}}
headers: PODIUM_AUDIT_HEADERS_FILE
ca.crt: PODIUM_AUDIT_TLS_CA_FILE
tls.crt: PODIUM_AUDIT_TLS_CERT_FILE
tls.key: PODIUM_AUDIT_TLS_KEY_FILE
{{- end -}}

{{/*
The existingSecret reference. The guard drops the block when existingSecret is
empty, because a secretRef with no name is rejected by the API server.
*/}}
{{- define "podium.envFrom" -}}
{{- if .Values.existingSecret }}
envFrom:
  - secretRef:
      name: {{ .Values.existingSecret }}
{{- end }}
{{- end -}}

{{/*
The registry's configuration environment, in order.
*/}}
{{- define "podium.env" -}}
{{- $signingKey := eq .Values.signing.mode "registry-key" }}
env:
  {{- if .Values.postgresql.enabled }}
  # A chart cannot read a secret's value, so the bundled database's
  # password reaches the DSN through the kubelet's $(VAR) expansion,
  # which resolves only variables defined earlier in this same env
  # list. Keep these two in this order, and keep both out of envFrom,
  # which that expansion does not read.
  #
  # The DSN takes lib/pq's keyword form rather than the postgres://
  # URL the driver also accepts, because the expansion substitutes
  # the password literally and a URL would have to carry it
  # percent-encoded. A password holding / ? # % or a space breaks
  # URL parsing, and `openssl rand -base64` emits / routinely, so the
  # URL form fails at connect time on an ordinary generated password
  # and reports it as an invalid port. Quoting the value here keeps a
  # password with a space intact. A single quote or a trailing
  # backslash is rejected when the DSN is parsed, so the pod fails
  # with a connection-string error. An embedded backslash is instead
  # stripped from the value the driver sends, so the database rejects
  # the credential and the pod reports a password-authentication
  # failure that names nothing about escaping. Avoid both.
  #
  # TLS is off because both ends are in-cluster and this database is
  # for evaluation.
  - name: PODIUM_PG_PASSWORD
    valueFrom:
      secretKeyRef:
        name: {{ .Values.postgresql.existingSecret }}
        key: {{ .Values.postgresql.passwordKey }}
  - name: PODIUM_POSTGRES_DSN
    value: "host={{ include "podium.pgFullname" . }} port=5432 user={{ .Values.postgresql.username }} password='$(PODIUM_PG_PASSWORD)' dbname={{ .Values.postgresql.database }} sslmode=disable"
  {{- end }}
  # The kubelet probes the pod over the cluster network, so the
  # registry must listen on all interfaces rather than on its
  # 127.0.0.1 default. values.yaml declared config.bind and no
  # template consumed it, which left every pod failing its probes.
  - name: PODIUM_BIND
    value: {{ .Values.config.bind | quote }}
  - name: PODIUM_REGISTRY_STORE
    value: {{ .Values.config.store.type | quote }}
  - name: PODIUM_OBJECT_STORE
    value: {{ .Values.config.objectStore.type | quote }}
  {{- if eq .Values.config.objectStore.type "s3" }}
  {{- with .Values.config.objectStore.bucket }}
  - name: PODIUM_S3_BUCKET
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.config.objectStore.region }}
  - name: PODIUM_S3_REGION
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.config.objectStore.endpoint }}
  - name: PODIUM_S3_ENDPOINT
    value: {{ . | quote }}
  {{- end }}
  {{- if .Values.config.objectStore.s3ForcePathStyle }}
  - name: PODIUM_S3_FORCE_PATH_STYLE
    value: "true"
  {{- end }}
  {{- end }}
  {{- if eq .Values.config.objectStore.type "filesystem" }}
  - name: PODIUM_FILESYSTEM_ROOT
    value: {{ .Values.config.objectStore.filesystemRoot | quote }}
  {{- end }}
  - name: PODIUM_VECTOR_BACKEND
    value: {{ .Values.config.vectorBackend.type | quote }}
  - name: PODIUM_EMBEDDING_PROVIDER
    value: {{ .Values.config.embeddingProvider.type | quote }}
  - name: PODIUM_IDENTITY_PROVIDER
    value: {{ .Values.config.identityProvider.type | quote }}
  {{- with .Values.config.identityProvider.issuer }}
  - name: PODIUM_OAUTH_ISSUER
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.config.identityProvider.audience }}
  - name: PODIUM_OAUTH_AUDIENCE
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.config.identityProvider.groupsClaim }}
  - name: PODIUM_OAUTH_GROUPS_CLAIM
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.config.identityProvider.idpGroupMapping }}
  - name: PODIUM_IDP_GROUP_MAPPING
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.config.bootstrapAdmins }}
  - name: PODIUM_BOOTSTRAP_ADMINS
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.config.defaultLayerVisibility }}
  - name: PODIUM_DEFAULT_LAYER_VISIBILITY
    value: {{ . | quote }}
  {{- end }}
  {{- if .Values.runtimeKeys.enabled }}
  # The variable names the JSON key file, and the volume mounts the
  # secret at the directory above it. Pointing it at mountPath makes
  # the registry read a directory, which it treats as a fatal boot
  # error rather than as an absent file.
  - name: PODIUM_RUNTIME_KEYS_PATH
    value: {{ printf "%s/%s" (trimSuffix "/" .Values.runtimeKeys.mountPath) .Values.runtimeKeys.key | quote }}
  {{- end }}
  # Every replica signs under the one key the Secret carries.
  # The variable names the key file inside the mount, as
  # PODIUM_RUNTIME_KEYS_PATH does, because the registry reads it as a
  # file. The loader reads an existing file and writes nothing, so the
  # read-only mount is sufficient.
  - name: PODIUM_SIGN
    value: {{ .Values.signing.mode | quote }}
  {{- if $signingKey }}
  - name: PODIUM_SIGN_KEY_PATH
    value: {{ printf "%s/%s" (trimSuffix "/" .Values.signing.mountPath) .Values.signing.key | quote }}
  {{- end }}
  # Public mode and its bind override travel together. The bind above
  # is 0.0.0.0 so the kubelet can reach the probes, and public mode
  # refuses a non-loopback bind on its own, so a chart that offered
  # only the first of these could not express public mode at all.
  {{- if .Values.config.publicMode }}
  - name: PODIUM_PUBLIC_MODE
    value: "true"
  {{- end }}
  {{- if .Values.config.allowPublicBind }}
  - name: PODIUM_ALLOW_PUBLIC_BIND
    value: "true"
  {{- end }}
  {{- /* The deadline on each object-store read during the §13.4 rewrite, a
  Go duration. The registry's default is 30s. */}}
  {{- with .Values.config.migrationObjectReadTimeout }}
  - name: PODIUM_MIGRATION_OBJECT_READ_TIMEOUT
    value: {{ . | quote }}
  {{- end }}
  {{- /* The audit destination list (§8.3). The default, stdout, writes each
  record as one JSON line to the container's standard output, where the
  cluster's log pipeline holds it under the platform's retention and outside
  the reach of §8.5 erasure. A file path on a writable volume, an http(s) URL,
  or an otlp+http(s) URL replaces it or joins it in a comma-separated list.
  This env: entry overrides a PODIUM_AUDIT_LOG_PATH that existingSecret
  supplies through envFrom. An empty value renders nothing, so the secret's
  value applies when it carries one; otherwise the pods keep the file under
  the home directory, which the read-only root filesystem cannot hold, and
  they refuse startup with config.audit_sink_unavailable. An extraEnv entry
  that sets PODIUM_TRACING=stdout beside a stdout destination refuses startup
  as well. */}}
  {{- with .Values.config.auditLogPath }}
  - name: PODIUM_AUDIT_LOG_PATH
    value: {{ . | quote }}
  {{- end }}
  {{- /* One variable per listed transport key and none for an unlisted one,
  because the registry refuses startup when a named file cannot be read
  (§13.12). The mapping is fixed by podium.auditTransportKeys. */}}
  {{- if .Values.audit.transportSecret.name }}
  {{- $keys := .Values.audit.transportSecret.keys | default list }}
  {{- range $key, $var := include "podium.auditTransportKeys" . | fromYaml }}
  {{- if has $key $keys }}
  - name: {{ $var }}
    value: {{ printf "%s/%s" (include "podium.auditTransportDir" $) $key | quote }}
  {{- end }}
  {{- end }}
  {{- end }}
  {{- /* The registry's stop, from the same values the pod's grace period is
  computed from (§13.1.2). An env entry wins over the same name arriving
  through envFrom. */}}
  - name: PODIUM_SHUTDOWN_DRAIN_DELAY
    value: {{ printf "%ds" (int64 .Values.shutdown.drainDelaySeconds) | quote }}
  - name: PODIUM_SHUTDOWN_TIMEOUT
    value: {{ printf "%ds" (int64 .Values.shutdown.timeoutSeconds) | quote }}
  {{- /* The cryptography profile (§13.12). An empty value renders nothing,
  because the registry refuses an empty PODIUM_CRYPTO_PROFILE rather than
  read it as unset (§13.1.2). */}}
  {{- with .Values.crypto.profile }}
  - name: PODIUM_CRYPTO_PROFILE
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.crypto.exceptions }}
  - name: PODIUM_CRYPTO_EXCEPTIONS
    value: {{ . | quote }}
  {{- end }}
  {{- with .Values.extraEnv }}
  {{- toYaml . | nindent 2 }}
  {{- end }}
{{- end -}}

{{/*
The registry pod's termination grace period: the drain delay plus three
shutdown deadlines plus 40 seconds, which covers the 35 seconds of flushes
§13.12 allows after the waits and leaves 5 seconds for the process to exit.

Spec: §13.1.2, §13.12 (Shutdown)
*/}}
{{- define "podium.terminationGracePeriodSeconds" -}}
{{- add (int64 .Values.shutdown.drainDelaySeconds) (mul 3 (int64 .Values.shutdown.timeoutSeconds)) 40 -}}
{{- end -}}

{{/*
Whether v is a whole number from min to max, as YAML (float64) or --set
(int64) supplies it. A string or a fraction is not. The bound keeps the
rendered duration and the grace period far below a Go duration's range; the
range comparison runs before the integer conversion, so a huge value cannot
overflow it.
*/}}
{{- define "podium.isWholeBetween" -}}
{{- $v := index . 0 }}{{- $min := index . 1 }}{{- $max := index . 2 }}
{{- if and (or (kindIs "int64" $v) (kindIs "float64" $v) (kindIs "int" $v)) (ge (float64 $v) (float64 $min)) (le (float64 $v) (float64 $max)) (eq (toString (int64 $v)) (toString $v)) }}true{{- end }}
{{- end -}}

{{/*
The container mounts. The Job keeps the runtime-keys mount so both pods read
identical configuration.
*/}}
{{- define "podium.volumeMounts" -}}
{{- $signingKey := eq .Values.signing.mode "registry-key" }}
{{- $auditTransport := .Values.audit.transportSecret.name }}
{{- if or .Values.objects.enabled .Values.runtimeKeys.enabled $signingKey $auditTransport }}
volumeMounts:
  {{- if .Values.objects.enabled }}
  - name: objects
    mountPath: {{ .Values.config.objectStore.filesystemRoot }}
  {{- end }}
  {{- if .Values.runtimeKeys.enabled }}
  - name: keys
    mountPath: {{ .Values.runtimeKeys.mountPath }}
    readOnly: true
  {{- end }}
  {{- if $signingKey }}
  - name: signing
    mountPath: {{ .Values.signing.mountPath }}
    readOnly: true
  {{- end }}
  {{- if $auditTransport }}
  - name: audit-transport
    mountPath: {{ include "podium.auditTransportDir" . }}
    readOnly: true
  {{- end }}
{{- end }}
{{- end -}}

{{/*
The pod volumes behind podium.volumeMounts.
*/}}
{{- define "podium.volumes" -}}
{{- $signingKey := eq .Values.signing.mode "registry-key" }}
{{- $auditTransport := .Values.audit.transportSecret.name }}
{{- if or .Values.objects.enabled .Values.runtimeKeys.enabled $signingKey $auditTransport }}
volumes:
  {{- if .Values.objects.enabled }}
  - name: objects
    persistentVolumeClaim:
      claimName: {{ .Values.objects.existingClaim | default (printf "%s-objects" (include "podium.fullname" .)) }}
  {{- end }}
  {{- if .Values.runtimeKeys.enabled }}
  - name: keys
    secret:
      secretName: {{ required "runtimeKeys.secretName is required when runtimeKeys.enabled" .Values.runtimeKeys.secretName }}
  {{- end }}
  {{- if $signingKey }}
  - name: signing
    secret:
      secretName: {{ required "signing.secretName is required unless signing.mode=none" .Values.signing.secretName }}
  {{- end }}
  {{- if $auditTransport }}
  - name: audit-transport
    secret:
      secretName: {{ $auditTransport }}
  {{- end }}
{{- end }}
{{- end -}}

{{/*
Node placement, so the Job lands where the Deployment's pods may land.
*/}}
{{- define "podium.scheduling" -}}
{{- with .Values.nodeSelector }}
nodeSelector:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.tolerations }}
tolerations:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- with .Values.affinity }}
affinity:
  {{- toYaml . | nindent 2 }}
{{- end }}
{{- end -}}
