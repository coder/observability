# Getting logs into Loki

Loki only stores what is pushed to it; it cannot query other systems. Two ways to see a log that
lives elsewhere:

| Approach | Use when |
|---|---|
| **Ship it to Loki** (this page) | You want one search box and the `component`/`level`/`logger` labels. |
| **Query in place**: add Grafana's CloudWatch Logs data source | The logs are only in CloudWatch and you rarely need them next to Coder's. Nothing is copied; you query CloudWatch from Grafana. |

## What the chart ships today

| Source | Labels | Notes |
|---|---|---|
| Every pod's container logs | `namespace`, `pod`, `container`, `job`, `node` | |
| Coder pods | plus `component` = `coderd` / `provisioner` / `workspace`, and `level`, `logger` for coderd and provisioners | `component` follows `global.coder.coderdSelector`, `provisionerdSelector` and `workspacesSelector`, the same selectors the dashboards use. |
| RDS logs | `source="rds"`, `db_instance`, `cloudwatch_log_group_name` | `cloudwatchLogs.enabled`, off by default. See below. |

## Hosts outside the cluster (journald, files)

For external provisioners, workspace proxies or anything running on a VM, run Alloy on the host and
push to the chart's Loki gateway. Expose the gateway to the host (an internal load balancer or
ingress; Loki has no auth by default, so keep it private).

```alloy
// /etc/alloy/config.alloy on the VM
loki.relabel "journal" {
  forward_to = []
  rule {
    source_labels = ["__journal__systemd_unit"]
    target_label  = "unit"
  }
  rule {
    source_labels = ["__journal__hostname"]
    target_label  = "host"
  }
}

loki.source.journal "host" {
  max_age       = "12h"
  relabel_rules = loki.relabel.journal.rules
  labels        = { source = "journald", component = "host" }
  forward_to    = [loki.write.default.receiver]
}

// Coder started by systemd (e.g. coder.service, coder-provisioner.service) lands in the journal above.
// Coder writes human logs to stderr; the chart parses level/logger for pods only. To get the same
// labels on a host, add a loki.process with the stage.regex from templates/_collector-config.tpl.

loki.write "default" {
  endpoint {
    url = "http://LOKI_GATEWAY/loki/api/v1/push"
  }
  external_labels = { cluster = "REPLACE_ME" }
}
```

The Alloy user needs to be in the `systemd-journal` group.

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

### Push-based alternatives

If you would rather not poll, subscribe the log groups to Kinesis Data Firehose with an HTTP
delivery to an Alloy instance running `loki.source.awsfirehose` (needs a Firehose-reachable HTTPS
endpoint and an access key header), which labels the stream and forwards to Loki:

```alloy
loki.source.awsfirehose "aws" {
  http {
    listen_address = "0.0.0.0"
    listen_port    = 9999
  }
  use_incoming_timestamp = true
  forward_to             = [loki.relabel.aws.receiver]
}

loki.relabel "aws" {
  rule {
    source_labels = ["__aws_cw_log_group"]
    target_label  = "log_group"
  }
  forward_to = [loki.write.default.receiver]
}
```

Alternative: [lambda-promtail](https://grafana.com/docs/loki/latest/send-data/lambda-promtail/)
subscribed to the log groups, no Firehose or public endpoint needed. ALB/NLB access logs and VPC flow
logs go to S3; lambda-promtail can read those too.
