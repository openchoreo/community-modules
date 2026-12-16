// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package opencost

import "time"

// OpenCost sanitizes Kubernetes label keys by replacing dots and dashes with
// underscores, so the openriti.dev/* labels are stored under these keys.
const (
	LabelNamespace      = "openriti_dev_namespace"
	LabelProject        = "openriti_dev_project"
	LabelProjectUID     = "openriti_dev_project_uid"
	LabelComponent      = "openriti_dev_component"
	LabelComponentUID   = "openriti_dev_component_uid"
	LabelEnvironment    = "openriti_dev_environment"
	LabelEnvironmentUID = "openriti_dev_environment_uid"
	LabelReleaseLineUID = "openriti_dev_release_line_uid"
	// LabelReleaseLineComponentUID is the component UID on a release line's pods, which don't
	// carry LabelComponentUID.
	LabelReleaseLineComponentUID = "openriti_dev_release_line_component_uid"
)

type AllocationResponse struct {
	Code int                     `json:"code"`
	Data []map[string]Allocation `json:"data"`
}

type Allocation struct {
	Name            string               `json:"name"`
	Properties      AllocationProperties `json:"properties"`
	Window          Window               `json:"window"`
	Start           time.Time            `json:"start"`
	End             time.Time            `json:"end"`
	CPUCost         float64              `json:"cpuCost"`
	RAMCost         float64              `json:"ramCost"`
	CPUEfficiency   float64              `json:"cpuEfficiency"`
	RAMEfficiency   float64              `json:"ramEfficiency"`
	TotalEfficiency float64              `json:"totalEfficiency"`
	CPUCoreHours    float64              `json:"cpuCoreHours"`
	RAMByteHours    float64              `json:"ramByteHours"`
}

type AllocationProperties struct {
	Namespace string            `json:"namespace"`
	Labels    map[string]string `json:"labels"`
}

type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

func (a Allocation) Label(key string) string {
	return a.Properties.Labels[key]
}
