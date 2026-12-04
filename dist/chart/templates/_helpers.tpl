{{/*
Expand the name of the chart.
*/}}
{{- define "forge-operator.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Create a default fully qualified app name.
We truncate at 63 chars because some Kubernetes name fields are limited to this (by the DNS naming spec).
If release name contains chart name it will be used as a full name.
*/}}
{{- define "forge-operator.fullname" -}}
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
{{- define "forge-operator.namespaceName" -}}
{{- .Release.Namespace }}
{{- end }}

{{/*
Resource name with proper truncation for Kubernetes 63-character limit.
Takes a dict with:
  - .suffix: Resource name suffix (e.g., "metrics", "webhook")
  - .context: Template context (root context with .Values, .Release, etc.)
Dynamically calculates safe truncation to ensure total name length <= 63 chars.
*/}}
{{- define "forge-operator.resourceName" -}}
{{- $fullname := include "forge-operator.fullname" .context }}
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
{{- define "forge-operator.selectorLabels" -}}
control-plane: controller-manager
app.kubernetes.io/name: {{ include "forge-operator.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
The Secret cert-manager writes the metrics certificate to, named per release.
*/}}
{{- define "forge-operator.metricsCertSecretName" -}}
{{- include "forge-operator.resourceName" (dict "suffix" "metrics-server-cert" "context" .) }}
{{- end }}

{{/*
Whether the manager runs with --leader-elect: on unless
manager.leaderElection is false, which is refused with more than one replica
since the replicas would all reconcile at once. Renders "true" or nothing.
*/}}
{{- define "forge-operator.leaderElect" -}}
{{- $enabled := or (not (hasKey .Values.manager "leaderElection")) .Values.manager.leaderElection }}
{{- if and (not $enabled) (gt (int .Values.manager.replicas) 1) }}
{{- fail "manager.leaderElection=false needs manager.replicas=1: without leader election every replica reconciles at once." }}
{{- end }}
{{- if $enabled }}true{{ end }}
{{- end }}

{{/*
The operator's cloud identity (cloud.* values). The policies come from
files/cloud, copied from each Terraform module's policies by make helm-chart, so the
chart, the Terraform modules and the docs grant the same.
*/}}

{{- define "forge-operator.cloudLabels" -}}
app.kubernetes.io/managed-by: {{ .Release.Service }}
app.kubernetes.io/name: {{ include "forge-operator.name" . }}
helm.sh/chart: {{ .Chart.Name }}-{{ .Chart.Version | replace "+" "_" }}
app.kubernetes.io/instance: {{ .Release.Name }}
app.kubernetes.io/component: cloud-identity
{{- end }}

{{/*
An AWS policy from files/cloud/aws, given as (dict "file" "operator" "context" $),
with the account filled in. Without a cluster the Pod Identity statements
are left out.
*/}}
{{- define "forge-operator.awsPolicy" -}}
{{- $ack := .context.Values.cloud.aws.ack }}
{{- $doc := .context.Files.Get (printf "files/cloud/aws/%s.json" .file) }}
{{- $doc = $doc | replace "${partition}" $ack.partition | replace "${account_id}" (include "forge-operator.awsAccount" .context) }}
{{- $doc = $doc | replace "${boundary_arn}" (include "forge-operator.awsBoundaryARN" .context) }}
{{- $doc = $doc | replace "${eks_region}" ($ack.clusterRegion | default "") | replace "${cluster_name}" ($ack.clusterName | default "") }}
{{- $policy := fromJson $doc }}
{{- $kept := list }}
{{- range $policy.Statement }}
{{- if or $ack.clusterName (not (hasPrefix "PodIdentity" .Sid)) }}
{{- $kept = append $kept . }}
{{- end }}
{{- end }}
{{- $_ := set $policy "Statement" $kept }}
{{- toJson $policy }}
{{- end }}

{{/*
The AWS account ID. YAML reads an unquoted one as a number, losing leading
zeros, so it must be a string.
*/}}
{{- define "forge-operator.awsAccount" -}}
{{- $id := required "cloud.aws.ack.accountID is required" .Values.cloud.aws.ack.accountID }}
{{- if not (kindIs "string" $id) }}
{{- fail "cloud.aws.ack.accountID must be quoted, as a string" }}
{{- end }}
{{- $id }}
{{- end }}

{{- define "forge-operator.awsARN" -}}
{{- printf "arn:%s:iam::%s:%s/%s" .context.Values.cloud.aws.ack.partition (include "forge-operator.awsAccount" .context) .kind .name }}
{{- end }}

{{- define "forge-operator.awsRoleARN" -}}
{{- include "forge-operator.awsARN" (dict "kind" "role" "name" .Values.cloud.aws.ack.roleName "context" .) }}
{{- end }}

{{- define "forge-operator.awsBoundaryARN" -}}
{{- include "forge-operator.awsARN" (dict "kind" "policy" "name" .Values.cloud.aws.ack.boundaryName "context" .) }}
{{- end }}

{{/*
The ConfigMap Azure Service Operator writes the operator identity's IDs to.
*/}}
{{- define "forge-operator.azureIdentityConfigMap" -}}
{{- include "forge-operator.resourceName" (dict "suffix" "azure-identity" "context" .) }}
{{- end }}

{{/*
Manager arguments for the cloud identity, as list items.
*/}}
{{- define "forge-operator.cloudArgs" -}}
{{- with .Values.cloud }}
{{- if .aws.ack.enabled }}
- --aws-permissions-boundary={{ include "forge-operator.awsBoundaryARN" $ }}
{{- with .aws.ack.clusterName }}
- --eks-cluster-name={{ . }}
- --eks-cluster-region={{ required "cloud.aws.ack.clusterRegion is required with clusterName" $.Values.cloud.aws.ack.clusterRegion }}
{{- end }}
{{- end }}
{{- with .azure.serviceOperator }}
{{- if .enabled }}
- --azure-subscription-id={{ required "cloud.azure.serviceOperator.subscriptionID is required" .subscriptionID }}
- --azure-resource-group={{ required "cloud.azure.serviceOperator.resourceGroup is required" .resourceGroup }}
- --azure-encryption-identity={{ required "cloud.azure.serviceOperator.encryptionIdentityID is required" .encryptionIdentityID }}
{{- with .keyVaultID }}
- --azure-key-vault={{ . }}
{{- end }}
{{- with .subnets }}
- --azure-subnets={{ join "," . }}
{{- end }}
{{- with .ipRanges }}
- --azure-ip-ranges={{ join "," . }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Manager environment for the cloud identity. Azure's workload identity
webhook keeps an AZURE_CLIENT_ID the container sets, so the client ID comes
from the ConfigMap Azure Service Operator writes once the identity exists,
and the pod waits for it.
*/}}
{{- define "forge-operator.cloudEnv" -}}
{{- if .Values.cloud.azure.serviceOperator.enabled }}
- name: AZURE_CLIENT_ID
  valueFrom:
    configMapKeyRef:
      name: {{ include "forge-operator.azureIdentityConfigMap" . }}
      key: clientId
{{- end }}
{{- end }}

{{/*
Manager pod labels for the cloud identity.
*/}}
{{- define "forge-operator.cloudPodLabels" -}}
{{- if .Values.cloud.azure.serviceOperator.enabled }}
azure.workload.identity/use: "true"
{{- end }}
{{- end }}

{{/*
ServiceAccount annotations for the cloud identity, merged under
serviceAccount.annotations, which win.
*/}}
{{- define "forge-operator.serviceAccountAnnotations" -}}
{{- $out := dict }}
{{- with .Values.cloud.aws.ack }}
{{- if and .enabled (eq .identity "irsa") }}
{{- $_ := set $out "eks.amazonaws.com/role-arn" (include "forge-operator.awsRoleARN" $) }}
{{- end }}
{{- end }}
{{- with merge (deepCopy (.Values.serviceAccount.annotations | default dict)) $out }}
{{- toYaml . }}
{{- end }}
{{- end }}

{{/*
ServiceAccount name to use.
When enabled, use the chart's ServiceAccount name.
When disabled, serviceAccount.name must be set; use "default" to pick the namespace default ServiceAccount.
*/}}
{{- define "forge-operator.serviceAccountName" -}}
{{- if .Values.serviceAccount.enabled }}
{{- include "forge-operator.resourceName" (dict "suffix" "controller-manager" "context" .) }}
{{- else }}
{{- required "serviceAccount.name is required when serviceAccount.enabled=false (set name: default explicitly to use the namespace default ServiceAccount)" .Values.serviceAccount.name }}
{{- end }}
{{- end }}
