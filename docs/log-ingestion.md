# Getting logs into Loki

Loki only stores what is pushed to it; it cannot query other systems. Two ways to see a log that
lives elsewhere:

| Approach | Use when |
|---|---|
| **Ship it to Loki** (this page) | You want one search box, the `component`/`level`/`logger` labels, and the SLO dashboards' log panels and Explore links to work. |
| **Query in place**: add Grafana's CloudWatch Logs data source | The logs are only in CloudWatch and you rarely need them next to Coder's. Nothing is copied; you query CloudWatch from Grafana. SLO dashboards will not show them. |

## What the chart ships today

| Source | Labels | Notes |
|---|---|---|
| Every pod's container logs | `namespace`, `pod`, `container`, `job`, `node` | |
| Coder pods | plus `component` = `coderd` / `provisioner` / `workspace`, and `level`, `logger` for coderd and provisioners | `component` follows `global.coder.coderdSelector`, `provisionerdSelector` and `workspacesSelector`, the same selectors the dashboards use. |
| Kubernetes events | `source="kubernetes-events"` | `alloy.kubernetesEvents.enabled`. OOMKilled, FailedScheduling, evictions, probe failures. Shown on the Kubernetes SLO dashboard. |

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

The chart cannot create AWS resources. The common recipe:

1. **RDS**: enable log exports to CloudWatch (`postgresql`, `upgrade`; slow queries need
   `log_min_duration_statement`).
2. **CloudWatch Logs → Kinesis Data Firehose** with a subscription filter, delivering over HTTP to an
   Alloy instance running `loki.source.awsfirehose` (needs a Firehose-reachable HTTPS endpoint and an
   access key header).
3. Alloy labels the stream and forwards to Loki:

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

Once RDS or AWS logs arrive, set `loggers` (or `logSelector`) in `catalog/rds/service.jsonc` or
`catalog/aws/service.jsonc` and run `make gen/slo`; their dashboards gain a logs panel and Explore links.

## Filtering logs on a dashboard

Every SLO service dashboard has a **Search logs** box (free text, case-insensitive) and a **Log level**
picker above its Logs panel. The panel menu's **Explore** entry opens the same query, with the current
filters, in Explore.
