# Security Policy

## Supported versions

`flecta` is pre-1.0. Until the first stable release, security fixes are provided
for the current `main` branch only. The latest tagged `v0.x.y` series receives
fixes for Critical/High issues; older pre-1.0 tags are not supported.

| Version | Supported |
|---|---|
| `main` (development) | ✅ |
| latest `v0.x` tag | ✅ (Critical/High) |
| older tags | ❌ |

## Reporting a vulnerability

**Please do not open a public issue for security problems.**

Use GitHub's private vulnerability reporting:
`https://github.com/baibeicha/flecta/security/advisories/new`
(this becomes available once the repository is public; before that, contact the
maintainer directly through the GitHub account `baibeicha`).

Include:

- affected version/commit and module path;
- a minimal reproduction (config + code + request) or a failing test;
- impact (what an attacker can achieve) and prerequisites;
- suggested fix, if you have one;
- whether you want public credit.

Do **not** include real secrets, production credentials, or customer data.
Redact tokens as `***redacted***`.

## Response targets

| Step | Target |
|---|---|
| Acknowledgment | 72 hours |
| Initial triage + severity | 7 days |
| Fix for Critical/High | 30 days |
| Fix for Medium | 90 days |
| Public advisory | after a fixed release, coordinated with the reporter |

If a fix takes longer, we publish a mitigation and a timeline.

## Scope

In scope: the `flecta` module and its official submodules in this repository
(`auth`, `auth/oidc`, `auth/storeredis`, `cache/*`, `config/*`, `db/*`, `grpc`,
`broker/*`, `web/*`, `otel`, `httpc`, `outbox`, `inbox`, `audit`, `flags`,
`resilience`, `stream`, `discovery`).

Out of scope: vulnerabilities in third-party services, misconfiguration of
external systems (reverse proxies, IdPs, databases), and issues that require a
compromised host or a malicious dependency. Please report those upstream.

## Safe harbor

We welcome good-faith research. Do not run denial-of-service tests against
public infrastructure, do not access data that is not yours, and give us a
reasonable window to fix the issue before disclosure. We will not pursue legal
action for research conducted under this policy.

## Security-relevant defaults

- The core module has no third-party dependencies.
- HTTP security headers, body/upload limits, trusted hosts, pprof/metrics off by
  default, CORS disabled by default.
- Cookie authentication is disabled by default; enabling it requires CSRF
  protection (double-submit + Origin/Referer checks).
- Kafka/gRPC/Redis clients require explicit opt-in for plaintext transport.
- Secrets are masked in config dumps and logs.
