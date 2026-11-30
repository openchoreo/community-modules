// Copyright 2026 The OpenChoreo Authors
// SPDX-License-Identifier: Apache-2.0

package prometheus

import "testing"

func TestBuildResourcePodLabels(t *testing.T) {
	got := BuildResourcePodLabels("default", "resource-uid", "project-uid", "environment-uid")
	want := `topk by (namespace, pod) (1, kube_pod_labels{job="kube-state-metrics",` +
		`label_openchoreo_dev_namespace="default",label_openchoreo_dev_project_uid="project-uid",` +
		`label_openchoreo_dev_resource_uid="resource-uid",label_openchoreo_dev_environment_uid="environment-uid"})`
	if got != want {
		t.Errorf("BuildResourcePodLabels() =\n%s\nwant\n%s", got, want)
	}
}

func TestResourceScopeLabelNames(t *testing.T) {
	got := BuildGroupLeftClause(ResourceScopeLabelNames())
	want := "group_left (label_openchoreo_dev_resource_uid, label_openchoreo_dev_project_uid, label_openchoreo_dev_environment_uid)"
	if got != want {
		t.Errorf("group_left clause = %q, want %q", got, want)
	}
}
