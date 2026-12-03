{{/*
Expand the name of the chart.
*/}}
{{- define "gitea-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "gitea-operator.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Namespace for generated references.
Always uses the Helm release namespace.
*/}}
{{- define "gitea-operator.namespaceName" -}}
{{- .Release.Namespace }}
{{- end }}

{{/*
Resource name with proper truncation for Kubernetes 63-character limit.
Takes a dict with:
  - .suffix: Resource name suffix (e.g., "metrics", "webhook")
  - .context: Template context (root context with .Values, .Release, etc.)
Dynamically calculates safe truncation to ensure total name length <= 63 chars.
*/}}
{{- define "gitea-operator.resourceName" -}}
{{- $fullname := include "gitea-operator.fullname" .context }}
{{- $suffix := .suffix }}
{{- $maxLen := sub 62 (len $suffix) | int }}
{{- if gt (len $fullname) $maxLen }}
{{- printf "%s-%s" (trunc $maxLen $fullname | trimSuffix "-") $suffix | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" $fullname $suffix | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}

{{/*
Labels that select the manager's pods. The release name keeps two releases
in one namespace from selecting each other's pods.
*/}}
{{- define "gitea-operator.selectorLabels" -}}
control-plane: controller-manager
app.kubernetes.io/name: {{ include "gitea-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
The Secret cert-manager writes the metrics certificate to, named per release.
*/}}
{{- define "gitea-operator.metricsCertSecretName" -}}
{{- include "gitea-operator.resourceName" (dict "suffix" "metrics-server-cert" "context" .) }}
{{- end }}

{{/*
Whether the manager runs with --leader-elect: on unless
manager.leaderElection is false, which is refused with more than one replica
since the replicas would all reconcile at once. Renders "true" or nothing.
*/}}
{{- define "gitea-operator.leaderElect" -}}
{{- $enabled := or (not (hasKey .Values.manager "leaderElection")) .Values.manager.leaderElection }}
{{- if and (not $enabled) (gt (int .Values.manager.replicas) 1) }}
{{- fail "manager.leaderElection=false needs manager.replicas=1: without leader election every replica reconciles at once." }}
{{- end }}
{{- if $enabled }}true{{ end }}
{{- end }}

{{/*
ServiceAccount name to use.
When enabled, use the chart's ServiceAccount name.
When disabled, serviceAccount.name must be set; use "default" to pick the namespace default ServiceAccount.
*/}}
{{- define "gitea-operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.enabled }}
{{- include "gitea-operator.resourceName" (dict "suffix" "controller-manager" "context" .) }}
{{- else }}
{{- required "serviceAccount.name is required when serviceAccount.enabled=false (set name: default explicitly to use the namespace default ServiceAccount)" .Values.serviceAccount.name }}
{{- end }}
{{- end }}
