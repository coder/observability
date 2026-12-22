# Coder service catalog

The machine-readable source is [`coder-observability/catalog/`](../coder-observability/catalog), one directory per service. SLO/SLI dashboards are generated from it. This page is the human view: what each service is, who depends on whom, and where the gaps are.

Derived from the Coder repo (`~/projects/coder`, Oct 2026). Metric names come from registration code and the generated metrics docs, not a live scrape. Each apdex SLI notes the buckets to verify.

## Dependency tree

An arrow means "is affected when the target fails". Start at coderd and follow the arrows when it breaches.

```
coderd ─┬─ postgres ──── rds ──── aws
        ├─ pubsub (embedded NATS | postgres) ── postgres
        ├─ provisioning ─┬─ postgres, pubsub
        │                └─ kubernetes, aws      (terraform target infra)
        ├─ tailnet (pgcoord, ServerTailnet, DERP) ─ postgres, pubsub
        ├─ wsproxy ─ tailnet, kubernetes
        ├─ agents ─ tailnet, pubsub, kubernetes
        ├─ auth (OIDC, external auth)
        ├─ notifications ─ postgres
        ├─ prebuilds ─ postgres, provisioning
        ├─ ai (AI Gateway) ─ postgres, pubsub
        ├─ coderagents (chat) ─ ai provider
        ├─ agentrelay ─ provisioning
        ├─ goruntime (process health of coderd)
        ├─ licensing ─ postgres
        ├─ entrypath (ALB, NLB, NAT) ─ aws
        └─ kubernetes ─ aws

ops (certificates, scrape health) stands alone: it is what keeps the platform observable, not part of the request path.
```

## Services

| Service | Dashboard | Data today | Logger label (substring) |
|---|---|---|---|
| coderd | `slo-coderd` | live | `coderd` |
| postgres | `slo-postgres` | live | `postgres`, `dbpurge`, `dbrollup` |
| pubsub | `slo-pubsub` | live (NATS has no server metrics) | `nats_pubsub`, `pubsub`, `pswatch` |
| provisioning | `slo-provisioning` | built-in live, external **mock** | `provisionerd`, `terraform`, `acquirer` |
| tailnet | `slo-tailnet` | live, some gated | `servertailnet`, `pgcoord`, `derp` |
| agents | `slo-agents` | live, some gated | `yamux`, `batchstats`, `metadata_batcher` |
| auth | `slo-auth` | live | `externalauth`, `idp-sync` |
| notifications | `slo-notifications` | live | `notifications` |
| prebuilds | `slo-prebuilds` | live | `prebuilds` |
| ai | `slo-ai` | live when enabled | `aibridged`, `ai-gateway` |
| coderagents | `slo-coderagents` | live when enabled | `chatd` |
| agentrelay | `slo-agentrelay` | live; many series appear on first event | `agent-relay`, `relay` |
| goruntime | `slo-goruntime` | live | none |
| entrypath | `slo-entrypath` | needs the CloudWatch exporter | none |
| ops | `slo-ops` | live (certificates need cert-manager) | none |
| licensing | `slo-licensing` | live | `quota_committer` |
| wsproxy | `slo-wsproxy` | health live, rest **mock** | `net.workspace-proxy`, `proxyhealth` |
| rds | `slo-rds` | **mock** | none |
| kubernetes | `slo-kubernetes` | this cluster live, others **mock** | none |

Left out on purpose: telemetry (outbound, non-fatal), dbcrypt (offline operation, no runtime metrics), SCIM (inbound only, no metrics). Redis does not exist in Coder.

## Things worth knowing

- **NATS is embedded in coderd and on by default.** It silently falls back to Postgres pubsub if a replica has no cluster host (`--cluster-host`). Both backends report through `coder_pubsub_*` with a `backend` label. NATS server internals (slow consumers, routes) are visible only in logs.
- **coderd exits on purpose** when pubsub is silent for 5 minutes ("pubsub Watchdog timed out"). Treat pubsub heartbeat loss as a page, not just process restarts.
- **Gated metrics** need flags on coderd: `--prometheus-collect-agent-stats` (all `coderd_agentstats_*` and `agent_*`), `--prometheus-collect-db-metrics` (per-query DB metrics). Both are off by default and cardinality-heavy.
- **External provisioners and wsproxy expose nothing** unless started with `--prometheus-enable`, and we do not scrape them yet.
- **`coderd_agents_connection_latencies_seconds` is a gauge**, so it cannot feed a histogram apdex. The tailnet latency SLI uses an apdex `gauge` instead: the share of agents (preferred DERP path only) at or under T.
- Prefer `coder_ai_gateway_*` over the legacy `coder_aibridged_*` aliases, which are scheduled for removal.

## Mock wire-up checklist

| What | To make real |
|---|---|
| RDS, AWS | Deploy a CloudWatch exporter (YACE or cloudwatch_exporter) for `AWS/RDS`, `AWS/ApplicationELB`, `AWS/NetworkELB`, `AWS/NATGateway`, `AWS/EBS`. Adjust metric names in the catalog to match. |
| Workspace proxies | Run `coder wsproxy server --prometheus-enable`, annotate pods for scraping, add a `cluster`/region external label. |
| External provisioners | Same: `--prometheus-enable` plus scrape annotation. |
| Other clusters' Kubernetes | Scrape kube-state-metrics and node-exporter there and ship with a `cluster` label. |
| Agent stats | Turn on `--prometheus-collect-agent-stats` on coderd (watch cardinality). |

## Known issues in this repo found along the way

- The DERP dashboard (`_dashboards_derp.json.tpl`, `configmap-dashboards-derp.yaml`) was rendered but never mounted; it now is, and the Tailnet dashboard links to it.
