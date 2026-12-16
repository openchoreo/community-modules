// Copyright 2026 The OpenRiti Authors
// SPDX-License-Identifier: Apache-2.0

package opensearch

import "strings"

// ReplaceDots replaces dots with underscores in a string.
// This is used to match Fluent-Bit's Replace_Dots behavior in the OpenSearch output plugin.
func ReplaceDots(s string) string {
	return strings.ReplaceAll(s, ".", "_")
}

// Kubernetes label keys used for log filtering and identification.
const (
	ComponentID   = "openriti.dev/component-uid"
	EnvironmentID = "openriti.dev/environment-uid"
	ProjectID     = "openriti.dev/project-uid"
	ReleaseLineID = "openriti.dev/release-line-uid"
	// ReleaseLineComponentID is the component UID on a release line's pods, which don't carry ComponentID.
	ReleaseLineComponentID = "openriti.dev/release-line-component-uid"
	ResourceID             = "openriti.dev/resource-uid"
	ResourceName           = "openriti.dev/resource"
	ReleaseLineName        = "openriti.dev/release-line"
	ComponentName          = "openriti.dev/component"
	EnvironmentName        = "openriti.dev/environment"
	ProjectName            = "openriti.dev/project"
	Version                = "version"
	VersionID              = "version_id"
	NamespaceName          = "openriti.dev/namespace"
	BuildID                = "build-name"
	BuildUUID              = "uuid"
	Target                 = "target"
)

// Target value constants for different log types.
const (
	TargetBuild   = "build"
	TargetRuntime = "runtime"
)

// Query parameter constants for log types.
const (
	QueryParamLogTypeBuild   = "BUILD"
	QueryParamLogTypeRuntime = "RUNTIME"
)

// OpenSearch field paths for querying Kubernetes labels in log documents.
const (
	KubernetesPrefix        = "kubernetes"
	KubernetesLabelsPrefix  = KubernetesPrefix + ".labels"
	KubernetesPodName       = KubernetesPrefix + ".pod_name"
	KubernetesContainerName = KubernetesPrefix + ".container_name"
	KubernetesNamespaceName = KubernetesPrefix + ".namespace_name"
)

// OpenSearch field paths with dots replaced by underscores in label keys.
var (
	OSComponentID   = KubernetesLabelsPrefix + "." + ReplaceDots(ComponentID)
	OSEnvironmentID = KubernetesLabelsPrefix + "." + ReplaceDots(EnvironmentID)
	OSProjectID     = KubernetesLabelsPrefix + "." + ReplaceDots(ProjectID)
	OSReleaseLineID = KubernetesLabelsPrefix + "." + ReplaceDots(ReleaseLineID)
	// OSReleaseLineComponentID is the component UID label path on a release line's pods.
	OSReleaseLineComponentID = KubernetesLabelsPrefix + "." + ReplaceDots(ReleaseLineComponentID)
	OSResourceID             = KubernetesLabelsPrefix + "." + ReplaceDots(ResourceID)
	OSVersion                = KubernetesLabelsPrefix + "." + ReplaceDots(Version)
	OSVersionID              = KubernetesLabelsPrefix + "." + ReplaceDots(VersionID)
	OSNamespaceName          = KubernetesLabelsPrefix + "." + ReplaceDots(NamespaceName)
	OSBuildID                = KubernetesLabelsPrefix + "." + ReplaceDots(BuildID)
	OSBuildUUID              = KubernetesLabelsPrefix + "." + ReplaceDots(BuildUUID)
	OSTarget                 = KubernetesLabelsPrefix + "." + ReplaceDots(Target)
)
