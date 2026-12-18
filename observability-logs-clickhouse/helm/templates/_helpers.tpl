{{/*
Copyright 2026 The OpenChoreo Authors
SPDX-License-Identifier: Apache-2.0
*/}}

{{/*
Environment variables for the adapter image's ClickHouse connection.
*/}}
{{- define "observability-logs-clickhouse.clickhouseEnv" -}}
- name: CLICKHOUSE_ENDPOINT
  value: {{ .Values.clickhouse.endpoint | quote }}
- name: CLICKHOUSE_DATABASE
  value: {{ .Values.clickhouse.database | quote }}
- name: CLICKHOUSE_LOGS_TABLE
  value: {{ .Values.clickhouse.logsTable | quote }}
- name: CLICKHOUSE_ALERT_RULES_TABLE
  value: {{ .Values.clickhouse.alertRulesTable | quote }}
- name: CLICKHOUSE_USERNAME
  valueFrom:
    secretKeyRef:
      name: {{ .Values.clickhouse.credentialsSecret.name | quote }}
      key: {{ .Values.clickhouse.credentialsSecret.usernameKey | quote }}
- name: CLICKHOUSE_PASSWORD
  valueFrom:
    secretKeyRef:
      name: {{ .Values.clickhouse.credentialsSecret.name | quote }}
      key: {{ .Values.clickhouse.credentialsSecret.passwordKey | quote }}
{{- end }}

{{- define "observability-logs-clickhouse.image" -}}
{{ .Values.adapter.image.repository }}:{{ .Values.adapter.image.tag | default .Chart.AppVersion }}
{{- end }}

{{- define "observability-logs-clickhouse.podSecurityContext" -}}
runAsUser: 10500
runAsGroup: 10500
runAsNonRoot: true
seccompProfile:
  type: RuntimeDefault
{{- end }}

{{- define "observability-logs-clickhouse.containerSecurityContext" -}}
allowPrivilegeEscalation: false
readOnlyRootFilesystem: true
capabilities:
  drop:
    - ALL
{{- end }}
