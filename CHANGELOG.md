# CHANGELOG

## Unreleased

- New "Coder SLO" Grafana folder with generated SLO/SLI dashboards (an overview, a service catalog and one per service) built from `coder-observability/catalog/` by `make gen/slo`. Panels whose source is not scraped yet show synthetic data marked `[MOCK]`, using a new built-in `testdata` datasource. New optional `cloudwatch-exporter` subchart (yet-another-cloudwatch-exporter, off by default) supplies the CloudWatch metrics behind the RDS and AWS dashboards; give its service account an IRSA role annotation or an EKS Pod Identity association with CloudWatch read access. Set `cloudwatch-exporter.regions` to the regions to read (default `us-east-1`) and add jobs with `cloudwatch-exporter.extraJobs` instead of overriding `config`. The exporter queries CloudWatch every five minutes (`scraping-interval: 300`) rather than on every Prometheus scrape, to keep `GetMetricData` costs down.
- The existing DERP dashboard is now mounted in Grafana (it was rendered but never mounted). New SLO dashboards: Entry path (ALB, NLB, NAT), Platform operations (certificates, scrape health), Go runtime, Agent relay and Coder Agents (split from AI Gateway).
- Loki logs gain a `component` label (`coderd`, `provisioner`, `workspace`) derived from `global.coder.coderdSelector`, `provisionerdSelector` and `workspacesSelector`. Coder log parsing (`level`, `logger`, multi-line joins) now applies to the pods those selectors match instead of every pod named `coder*`; if your pods don't match the selectors, set them.
- New optional `cloudwatch-exporter` subchart (yet-another-cloudwatch-exporter, off by default) brings CloudWatch metrics for RDS, load balancers (ALB, NLB), NAT gateways and EBS volumes into Prometheus as `aws_<service>_<metric>_<statistic>` series. Give its service account an IRSA role annotation, or associate the `cloudwatch-exporter` service account with an IAM role through EKS Pod Identity; the role needs `cloudwatch:GetMetricData`, `GetMetricStatistics`, `ListMetrics` and `tag:GetResources`.
- New optional `cloudwatchLogs` collector (a single-replica Alloy, off by default) polls CloudWatch Logs for RDS instances and ships them to Loki with `source="rds"` and `db_instance` labels. The instance must export its logs to CloudWatch; the receiver is experimental in Alloy.
- Kubernetes events are shipped to Loki with `source="kubernetes-events"` (`alloy.kubernetesEvents`), with RBAC to read them.
- BREAKING: replaces the `grafana-agent` subchart with Grafana Alloy (`alloy` chart 1.13.1). Rename any `grafana-agent:` values overrides to `alloy:`.
- Pod `job` label changes from `<ns>/grafana-agent/grafana-agent` to `<ns>/alloy/alloy`; update queries and alerts that match the old label.
- Alloy listens on port 12345 instead of 80.
- Series now carry the labels common Kubernetes dashboards select on. cAdvisor series get a `node` label, kube-state-metrics' own `node` label is no longer overwritten by the node its pod runs on, and `node_*` series keep their `instance` label (it is still dropped on everything else).
- New `global.telemetry.metrics.externalLabels` adds labels (for example `cluster`) to every series the collector writes. Empty by default.
- New `alloy.kubeletVolumeStats` scrapes `kubelet_volume_stats_*` (PVC capacity and usage) from each kubelet, enabled by default. Set `alloy.kubeletVolumeStats.enabled: false` to turn it off.
- New `alloy.kubeletTLS` configures TLS for the cAdvisor and kubelet scrapes. The defaults (`insecure_skip_verify: true`) match the previous behaviour; set `insecure_skip_verify: false` and `ca_file` to verify the kubelet certificate.
- Alloy `ClusterRole` is narrowed to `pods`, `nodes` and `nodes/metrics`. It no longer grants read access to `secrets` and `configmaps`. If you add components through `alloy.extraBlocks` that need more access, override `alloy.rbac.rules` and `alloy.rbac.clusterRules`.
- `node_uname_info` carries the Kubernetes node name in its `nodename` label instead of the OS hostname, so dashboards that match it against `kube_node_info`'s `node` work when nodes are named by instance ID.
- BREAKING: `kube-state-metrics` and `prometheus-node-exporter` are now top-level subcharts instead of dependencies of the `prometheus` subchart, so they can run without the Prometheus server. Move any overrides from `prometheus.kube-state-metrics:` and `prometheus.prometheus-node-exporter:` to top-level `kube-state-metrics:` and `prometheus-node-exporter:`. With default values the rendered manifests are unchanged. The chart now fails to render if an old-style override is still set under `prometheus.`, instead of silently ignoring it. `prometheus-node-exporter` is pinned to 4.56.1 and no longer follows the `prometheus` chart's version; bump it by hand.
- New `global.telemetry.metrics.remoteWriteURL` points the collector at a Prometheus outside this release. It can then be combined with `prometheus.enabled: false`, which previously failed to render. Empty by default, which keeps writing to the bundled Prometheus. With the bundled Prometheus disabled, the Loki ruler's remote-write URL and Grafana's `metrics` datasource still point at it, so also disable Loki and Grafana (or override those URLs), and note that the release's own alert rules are not evaluated. The receiving Prometheus needs `--web.enable-remote-write-receiver` (and `--enable-feature=native-histograms` if `global.telemetry.metrics.native_histograms` is on), and each writing cluster needs a distinct `global.telemetry.metrics.externalLabels` (for example `cluster`), or series from different clusters collide. For authentication, TLS, headers or queue tuning, set `global.telemetry.metrics.remoteWriteExtraConfig` to extra Alloy configuration for the `endpoint` block (read secrets with `sys.env("NAME")`); the chart's own relabelling and `externalLabels` stay in place.

## v0.3.0

- Adding prebuilt workspace dashboard & alerts

## v0.2.1

- Upgraded subcharts
  - Loki: upgraded to v6.7.1 -> v6.7.3
- FIX: `listen-address` duplicate removed in `prometheus-config-reloader`

## v0.2.0

- Upgraded subcharts
  - Grafana: upgraded from v7.3.7 -> v7.3.12
  - Prometheus: upgraded to v25.18.0 -> v25.24.1
  - Loki: upgraded to v6.3.4 -> v6.7.1

## v0.1.0

- Lint Helm chart in CI

## v0.0.2 -> v0.0.11

- Several stability & configurability improvements

## v0.0.1

- Initial release
