# SLO dashboards: known gaps and future iterations

Ordered by how soon an SRE asks the question.

1. **Error budget and burn rate.** Tiles show the current ratio against the target, not budget left over a 28/30-day window. Add recording rules, multi-window burn-rate views and alerts. The chart default retention is 14 days (`prometheus.server.retention`) and our deployments keep 30, so a 28/30-day window is a tight fit and needs longer retention or recording rules with downsampling. Cannot be tested on the kind or test infrastructure; revisit on a real deployment.
2. **Who is affected.** No breakdown by coderd replica, route, template, organization or proxy region. Add `cluster`, `namespace` and `pod` dashboard variables.
3. **What changed.** No annotations for coderd version changes, deploys or firing alerts.
4. **User-journey SLIs.** Can a user start a workspace and connect within N minutes: build success and duration, time to first agent connect, login success.
5. **Black-box checks.** No synthetic probe of the login page or `/healthz`, and no canary workspace build.
6. **Forecasting.** Time-to-full (`predict_linear`) for disk, PVCs, DB connections, IP exhaustion. PVC usage has no data on kind. AWS service quotas (EC2 vCPU, EIPs) are still mocked.
7. **External dependencies.** Certificate expiry, DNS, OIDC provider, Git providers, image pull failures, Terraform registry.
8. **Data trust.** "No data" (idle) and "not scraped" both show grey. Add a scrape-health panel (`up` per target, and which metrics are gated off by missing coderd flags).
9. **Ownership.** Catalog entries have no owner, severity or escalation; most runbook links are empty.
10. **Correlation.** Link panels to Tempo traces and Pyroscope profiles.

## Smaller items

- Postgres errors SLI: an idle-traffic guard (`minRate`) now shows n/a instead of a false red, but the underlying idle failure rate (about 40% `success="false"`, all `retries="0"`) is still unexplained and needs a better signal.
- Kubernetes: confirm `kube_pod_container_resource_requests` excludes terminated pods; the CPU/memory-requested panels read high if it does.
- The existing DERP dashboard is not mounted.
- Not tested on a real deployment: external provisioners, workspace proxies, RDS/AWS log ingestion (see `log-ingestion.md`).
- `compiled/resources.yaml` needs regenerating with the CI toolchain (`make build`).

## From the code review (2026-11-11)

- Alloy `stage.match` selectors for `component` render as `{}` or malformed if `coderdSelector`/`workspacesSelector` is blanked; wrap each block in an `if` or `fail` with a message.
- Coder log parsing (`level`, `logger`, multiline) is now selector-driven (`component=~"coderd|provisioner"`) instead of `pod=~"coder.*"`; add a CHANGELOG line.
- `alloy.kubernetesEvents.enabled` defaults on and adds cluster-wide `events` read; users who override `alloy.rbac.clusterRules` wholesale lose it. Document, or default off.
- `$agent.kubernetesEvents.enabled` has no nil guard for an explicit `null`.
- Generator: empty catalog is accepted, no uid collision check (`slo-catalog` vs a service named `catalog`), no tests for validation failures.
- CI: `README.md` and `compiled/resources.yaml` need `make build readme`; confirm the lint job has Go.
- CHANGELOG should mention the catalog dashboard.

## Dependency model and provisioning view (2026-11-11)

- Graph now follows "what must be healthy for this to work": coderd → postgres, pubsub, auth, kubernetes; wsproxy, provisioning, agents, tailnet and the coderd subsystems → coderd.
- Workspaces are deliberately not a catalog node (too many series). The provisioning dashboard aggregates builds by outcome, action, template, owner, provisioner type and node instead.
- Still open: hard vs soft dependency markers, entry path (DNS, TLS, load balancer), external services as nodes (registries, Git, SMTP, LLM), workspace storage (EBS/EFS), failures by node (needs Coder to expose the build target), and failure views aimed at template authors.
- SRE-review items: see the numbered list above; treat its calls-outs as follow-ups.

## Next verification on real infrastructure

- Postgres SLIs (tx errors, apdex, connections) against real RDS-backed traffic, including the idle failure rate noted above.
- Tailnet apdex (T=0.1) and DERP limits: bucket bounds unchecked.
- Whether stopped-workspace agents report `lifecycle_state="off"` (agents connected SLI filters on it).
- Whether `coderd_license_warnings` fires on approaching license expiry (no expiry timestamp metric exists).
- Apdex tiles against real traffic, and the `provisioner` Loki component with external provisioners.
