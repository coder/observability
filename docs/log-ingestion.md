# Getting logs into Loki

Loki only stores what is pushed to it; it cannot query other systems.

## What the chart ships today

| Source | Labels | Notes |
|---|---|---|
| Every pod's container logs | `namespace`, `pod`, `container`, `job`, `node` | |
| Coder pods | plus `component` = `coderd` / `provisioner` / `workspace`, and `level`, `logger` for coderd and provisioners | `component` follows `global.coder.coderdSelector`, `provisionerdSelector` and `workspacesSelector`, the same selectors the dashboards use. |
| RDS logs | `source="rds"`, `db_instance`, `cloudwatch_log_group_name` | `cloudwatchLogs.enabled`, off by default. See below. |

## RDS and other AWS logs

The chart cannot create AWS resources, so first **enable log exports to CloudWatch** on the RDS
instance (`postgresql`, `upgrade`; slow queries need `log_min_duration_statement`).

### Built-in poller

Set `cloudwatchLogs.enabled: true` to run a second, single-instance Alloy that polls CloudWatch Logs
(`otelcol.receiver.awscloudwatch`) and pushes to Loki. It is separate from the per-node collector
because that one runs on every node and would ship each log once per node, and the receiver does not
support clustering. It runs as a StatefulSet with a 1Gi volume (`cloudwatchLogs.controller.volumeClaimTemplates`)
that holds the receiver's checkpoints, so a restart resumes where it stopped, and a rollout stops the old
pod before starting the new one.

- Each entry under `cloudwatchLogs.pipelines` is one source. The default `rds` entry discovers log groups
  under `logGroupPrefix` (default `/aws/rds/instance`) in `cloudwatchLogs.region`, every
  `cloudwatchLogs.pollInterval`. Lines get `source="rds"` and a `db_instance` label taken from the part of
  the log group name after the prefix. Add another entry, with its own prefix, `source` and `groupLabel`, to
  collect other log groups with the same Alloy instead of deploying another one.
- Give the `cloudwatch-logs-collector` service account an IRSA role annotation, or associate it with a
  role through EKS Pod Identity. The role needs `logs:DescribeLogGroups`, `logs:DescribeLogStreams`
  and `logs:FilterLogEvents`.
- The receiver is experimental in Alloy. Upstream also had a bug: it permanently dropped events that
  CloudWatch made visible after the receiver had polled past their timestamp
  ([opentelemetry-collector-contrib#52886](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52886)).
  It is fixed with a `logs.delay` option in collector v0.166.0, but no Alloy release exposes it yet
  (grafana/alloy#7795, expected in Alloy 1.24.0), and the chart pins an older Alloy. Until then a longer
  `pollInterval` reduces the loss, which is why the default is `5m`.
- If the volume is lost, the receiver has no checkpoint and starts again from its configured `start_from` or
  `initial_lookback` (neither is set here), which can re-ingest what CloudWatch still retains. Keep the claim
  when you uninstall and reinstall.

### Other options

Pushing the logs instead (Kinesis Data Firehose into `loki.source.awsfirehose`, or
[lambda-promtail](https://grafana.com/docs/loki/latest/send-data/lambda-promtail/)) would also work, but this chart
does not deploy a receiver for it. To query CloudWatch from Grafana without copying anything, add Grafana's
CloudWatch Logs data source yourself; the chart does not provision one.
