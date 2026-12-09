# Copyright 2026 The OpenChoreo Authors
# SPDX-License-Identifier: Apache-2.0

require "open3"
require "tempfile"
require "yaml"

chart = File.expand_path("../helm", __dir__)
collector = YAML.safe_load_file(File.join(chart, "values.yaml")).fetch("opentelemetry-collector").fetch("image")
image = "#{collector.fetch('repository')}:#{collector.fetch('tag')}"
transform = "transform/component_identity"

{
  "singleCluster" => ["k8sattributes", "tail_sampling", transform],
  "multiClusterReceiver" => ["tail_sampling", transform],
  "multiClusterExporter" => ["k8sattributes", "tail_sampling"],
}.each do |mode, expected_processors|
  output, status = Open3.capture2(
    "helm", "template", "identity-test", chart,
    "--show-only", "templates/opentelemetry-collector/configMap.yaml",
    "--set", "global.installationMode=#{mode}",
    "--set", "opentelemetryCollectorCustomizations.tailSampling.enabled=true",
    "--set", "opentelemetryCollectorCustomizations.http.observabilityPlaneUrl=collector:4317",
  )
  abort "Helm rendering failed for #{mode}" unless status.success?

  relay = YAML.safe_load(output).fetch("data").fetch("relay")
  config = YAML.safe_load(relay)
  pipelines = config.fetch("service").fetch("pipelines")
  unless pipelines.keys == ["traces"] && pipelines.fetch("traces").fetch("processors") == expected_processors
    abort "Unexpected pipelines or processor order for #{mode}"
  end

  if expected_processors.include?(transform)
    statements = config.fetch("processors").fetch(transform).fetch("trace_statements")
    unless statements.map { |group| group.fetch("context") } == ["span", "resource"]
      abort "The component UID must be placed on every span before deleting the resource attribute"
    end
  elsif config.fetch("processors").key?(transform)
    abort "The forwarding Collector must preserve resource-level identity"
  end

  Tempfile.create(["collector", ".yaml"]) do |file|
    file.write(relay)
    file.flush
    file.chmod(0o644)

    valid = system(
      "docker", "run", "--rm",
      "-e", "MY_POD_IP=127.0.0.1",
      "-e", "OPENOBSERVE_USERNAME=synthetic@example.com",
      "-e", "OPENOBSERVE_PASSWORD=synthetic",
      "-v", "#{File.realpath(file.path)}:/collector.yaml:ro",
      image, "validate", "--config=/collector.yaml",
    )
    abort "Collector rejected the rendered configuration for #{mode}" unless valid
  end
  puts "Validated #{mode}"
end
