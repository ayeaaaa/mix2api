# Gate F status

Gate F is the final release gate for **v2.0.x**. This document is intentionally
not a signoff: it records what is proven by automated tests and what still
requires a manual run.

| Gate | Status | Evidence |
| --- | --- | --- |
| CGO=0 Linux amd64/arm64/armv7 builds | PASS | `make dist` builds `linux-amd64`, `linux-arm64`, `linux-armv7`; GOARM is embedded and validated |
| Windows amd64 / macOS amd64+arm64 builds | PASS | release matrix + Windows cross-build |
| OpenWrt amd64/arm64/armv7 assets | PASS (inspect) | archives contain init script, UCI config, binary |
| Portable Unix/Windows launchers | PASS (inspect) | start/stop scripts in portable archives |
| SHA256SUMS + SPDX SBOM + release manifest | PASS | checksums cover all archives, SBOM, and `release.json`; `sha256sum -c` passes |
| Reproducible binary for fixed metadata | PASS | two fixed-ldflags builds are byte-identical |
| Dockerfile multi-stage CGO=0 non-root healthcheck | PASS | local `docker build` + healthcheck as UID 10001; `/app` is read-only |
| Multi-arch image / arm64 runtime | PASS (local) | real `linux/arm64` build has AArch64 ELF, runs under QEMU, healthcheck `healthy`; multi-platform OCI index contains amd64+arm64; local registry push/pull and arm64 pull/run passed: `docs/smoke/2026-11-11-ci-multiarch.md`, `docs/smoke/2026-11-11-local-registry-multiarch.md` |
| Compose assets + data volumes | PASS (inspect) | root/deploy compose files |
| Update install/backup/rollback + journal recovery | PASS (fake) | exact original-schema journal (no `old_path`/`existed`), per-entry persisted recovery, crash-state, initial-journal, RC→final, manifest-less rollback, and prune tests |
| Update on a real service + real archive | **PARTIAL** | Real archive install/rollback passed locally; real systemd stop/start + install/rollback passed: `docs/smoke/2026-11-11-systemd-update.md`; Windows amd64 binary + `.cmd` hooks install/rollback passed under Wine: `docs/smoke/2026-11-11-windows-wine-update.md` |
| Real Windows SCM/service execution | **PENDING** | Requires a Windows host/VM; Wine only validates the binary and `.cmd` hook path |
| Migration fixture round-trip, unknown keys, partial failure | PASS | `internal/core/migrate` tests |
| Migration against real v1.6.5 data | PASS | 8,422,103 bytes / 11,456 usage rows migrated and rolled back byte-identically; source tree unchanged |
| Oracle harness normalizer/loopback provenance | PASS | `tests/oracle/harness` tests |
| Selected v1.6.5 oracle recording + v2 comparison | **PARTIAL** | Core 24 cases: 14 exact/10 documented; WorkBuddy 18 cases: 12 exact/6 documented (additive model/usage fields + log-store scope); media 13 cases: 11 exact/2 documented (additive task stats and media-usage-row fields); failure suites: Raccoon 5/5, CodeArts 5/5, WorkBuddy 5/5 exact. Fixtures under `tests/oracle/recorded/`. |
| Real-account smoke on dedicated accounts | **PARTIAL (media waived)** | Chat/stream passed on all exits; CN Responses/Messages/usage passed; mutable WorkBuddy CN checkin/growth/streak, CodeArts checkin, Raccoon credits/reward passed idempotently. Real media smoke explicitly waived by owner on 2026-11-11; fake media oracle covers success paths. |
| 200 concurrent SSE p95 first byte | PASS (local fake) | `tests/load` 3-round p95 313–328 ms, p99 324–338 ms, 0 failures, threshold 2000 ms; earlier in-process-fake run p95 162 ms |
| v1.6.5 performance baseline comparison | PASS (local fake) | `tests/load/v1-baseline.json` + `v2-baseline.json`: v1 p95 1520–1571 ms, v2 p95 313–328 ms, ratio 0.208 (target ≤1.2), 3 rounds each, 0 failures |
| Dependency vulnerability scan | PASS (no reachable) | `govulncheck -show verbose ./...`: 0 reachable code/package vulnerabilities; one unreachable module finding `GO-2026-5024` in `x/sys@v0.28.0` (fixed `v0.44.0`), recorded in `docs/security-scan.md` |
| Release workflow syntax/gate guards | PASS (local inspect) | YAML parses; publish and container jobs require publish + Gate F; strict no-`v` version gate; `v`-prefixed image/tag identity tested |
| Release workflow dry-run in CI | PASS (local act) | `act` workflow_dispatch verify job at `ed3ab31`: make check/race, Windows/macOS builds, 14-asset dist, checksums, inventory, artifact upload all passed; `publish=false` skipped container/publish. Not a GitHub-hosted run: `docs/smoke/2026-11-11-ci-multiarch.md` |
| v2.1.1 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.1.1>; tag/commit `065281a`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:12900de...`; arm64 pulled from GHCR, ran `2.1.1`; local containers healthy: `docs/smoke/2026-11-12-release-2.1.1.md` |
| v2.1.0 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.1.0>; tag/commit `f998d89`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:33826ba...`; arm64 pulled from GHCR, ran `2.1.0`; local containers healthy: `docs/smoke/2026-11-11-release-2.1.0.md` |
| v2.0.7 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.7>; tag/commit `ac01e77`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:7b54830...`; arm64 pulled from GHCR, ran `2.0.7`; local containers healthy: `docs/smoke/2026-11-11-release-2.0.7.md` |
| v2.0.7 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.7>; tag/commit `ac01e77`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:7b54830...`; arm64 pulled from GHCR, ran `2.0.7`; local containers healthy: `docs/smoke/2026-11-11-release-2.0.7.md` |
| v2.0.6 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.6>; tag/commit `f7f4904`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:5381e1e...`; arm64 pulled from GHCR, ran `2.0.6`; local containers healthy: `docs/smoke/2026-11-11-release-2.0.6.md` |
| v2.0.5 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.5>; tag/commit `0ebc996`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:2e0e9db...`; arm64 pulled from GHCR, ran `2.0.5`; local containers healthy: `docs/smoke/2026-11-11-release-2.0.5.md` |
| v2.0.4 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.4>; tag/commit `32c6334`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:7e08f6e...`; arm64 pulled from GHCR, ran `2.0.4`; local containers healthy: `docs/smoke/2026-11-11-release-2.0.4.md` |
| v2.0.3 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.3>; tag/commit `1f66ba9`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:ff8d8be...`; arm64 pulled from GHCR, ran `2.0.3`; local containers healthy: `docs/smoke/2026-11-11-release-2.0.3.md` |
| v2.0.2 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.2>; tag/commit `76e525c`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:6114327...`; arm64 pulled from GHCR, ran `2.0.2`, and `/health` passed: `docs/smoke/2026-11-11-release-2.0.2.md` |
| v2.0.1 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.1>; tag/commit `f6c500d`; 14 assets checksum-verified; GHCR index `sha256:bba08e0...`; arm64 pulled from GHCR and healthy: `docs/smoke/2026-11-11-release-2.0.1.md` |
| v2.0.0 tag / GitHub release / GHCR push | **PASS** | Release: <https://github.com/ayeaaaa/mix2api/releases/tag/v2.0.0>; tag/commit `917f683`; 14 assets re-downloaded and checksum-verified; GHCR index `sha256:edb4686...`; arm64 pulled from GHCR and healthy: `docs/smoke/2026-11-11-release.md` |

## Gate F decision

**Released by owner approval on 2026-11-11 with one accepted runtime gap.**
Selected fake-upstream oracle recordings are complete, and the v1/v2
fake-upstream performance baseline meets the 1.2x p95 target (ratio 0.208;
local evidence only). Real-account chat/stream and mutable flows passed; real
media smoke is waived. Real-archive install/rollback passed on a local root, on
a temporary systemd service, and with the Windows binary + `.cmd` hooks under
Wine. CI verify, multi-arch arm64 runtime, and a local registry push/pull
passed. Dependency scanning found no reachable vulnerabilities. The owner
explicitly approved the final `2.0.0` release while accepting that real Windows
SCM/service execution remains unverified. The source is published on `main` of
`ayeaaaa/mix2api`; v1.6.6 is archived as a tag/release and history.

**v2.0.2 addendum:** the patch release publishes the dashboard total-quota
column and the Raccoon daily-activity check-in ported from PR #3. The new
behavior is covered by unit, route, scheduler, dashboard-contract, and fake-
upstream tests; the existing v1.6.5 oracle baseline predates it and was not
re-recorded for this patch.

**v2.0.3 addendum:** this patch fixes migrated usage-cache adoption. Copied
checkpoints are validated by size/offset/tail, and v1 global analytics/series
checkpoints are reused only by the all-realm view. The change is covered by
cache, realm-isolation, analytics, and series tests; the full `make check` and
`make race` suites pass.

**v2.0.4 addendum:** this patch removes the post-midnight cold scan. A missing
current-day analytics bucket is treated as empty, and migrated v1 series
caches can serve open windows whose current minute/hour has no rows yet.
Regression tests cover both cases; `make check` and `make race` pass.

**v2.0.5 addendum:** this patch removes the dominant full-scan CPU hotspot.
Pricing uses an immutable timeline internally and a per-scan `RowPricer`; a
19.5k-row local full `/usage` scan drops from about 75.7s to about 0.82s.
`make check` and `make race` pass.

**v2.0.6 addendum:** aggregation scans now decode through a compact `scanRow`
struct, avoiding a per-line `json.Decoder` and most interface boxing while
keeping `Row` as the compatibility boundary. The same local full `/usage` scan
drops from about 0.82s to about 0.60s; `make check` and `make race` pass.

**v2.8.0 addendum:** adds server-side recent-request filters/failure details,
one-shot Messages affinity, bounded Key/CodeArts concurrency waits, opt-in loose
billing cleanup, and operational campaign automation (portal tasks, Starbucks /
Reporter's Day, real skill-share channels, real template scenes). `make check`,
`make race`, and dashboard JS suites pass. Published as `v2.8.0` at `58fcbcc`;
evidence: `docs/smoke/2026-11-13-release-2.8.0.md`. No media or Windows SCM gate
changed.

**v2.0.7 addendum:** analytics now has a persistent SQLite rollup keyed by
day/realm/account/model/key. It advances by log offset and is only used when the
analytics view cache is invalid; missing/corrupt data falls back to the scan.
On a local 19.5k-row ledger the first build takes about 0.64s and later reads
take about 3ms. `make check` and `make race` pass.

**v2.1.0 addendum:** optional dashboard branding is covered by settings
validation tests, dashboard contract/hash tests, JS harness tests and a real
browser smoke (tab title, sidebar title/mark, favicon). API, health and update
identity are unchanged. `make check` and `make race` pass.

**v2.1.1 addendum:** cache entries preserve other realms, unchanged
checkpoints skip rewrites, Chat Completions recovers declared printed DSML tool
calls, in-band stream errors fail closed, and CodeArts/Raccoon preserve legacy
`functions` / `tool_choice=none` declarations. Covered by Go tests and the full
`make check` / `make race` suites.

**v2.2.0 addendum:** WorkBuddy International/China can opt into an in-process
uTLS bridge that reproduces the official Node/OpenSSL ClientHello (18 ciphers,
10 extensions, no ALPN). JA3/JA4, unauthenticated CONNECT, direct,
HTTP/HTTPS/SOCKS5 proxy, keep-alive, certificate failure, and live upstream
handshakes pass. The build baseline moved to Go 1.26 and uTLS 1.8.2;
`govulncheck` reports 0 vulnerabilities. Real-account WorkBuddy China chat and
SSE through the bridge passed on 2026-11-12. Published as `v2.2.0` at
`de1d650`; evidence: `docs/smoke/2026-11-12-release-2.2.0.md`.

**v2.3.0 addendum:** the dashboard is now single-layout, with module-grouped
navigation and provider-scoped accounts/settings; CodeArts uses the shared
daily check-in scheduler; WorkBuddy account views expose finite-expiry credit
totals; and the Usage page can scope every analytics request to the selected
realm with stale-response guards. `make check`, `make race`, and the 9/9
dashboard JS suites pass. Published as `v2.3.0` at `62fddc7`; evidence:
`docs/smoke/2026-11-12-release-2.3.0.md`. No real media or Windows SCM execution
was added; the existing media waiver and Windows gate remain unchanged.

**v2.3.1 addendum:** an API key without a bound realm now prefers the persisted
active realm when multiple providers expose the same model, then falls back to
the previous provider order if the active catalog does not contain it. Explicit
realm and bound-key precedence are unchanged. Regression tests and `make check`
/ `make race` pass. Published as `v2.3.1` at `8a26e9a`; evidence:
`docs/smoke/2026-11-12-release-2.3.1.md`. No media or Windows SCM gate changed.

**v2.3.2 addendum:** the Buddy check-in badge now treats a successful
`lastCheckin` record for the current day as authoritative, so an earlier
scheduler retry failure cannot overwrite it; failures remain in the activity
history. Dashboard asset hash/size metadata and a 10th JS suite cover the case.
`make check`, `make race`, and the 10/10 dashboard JS harness pass. Published as
`v2.3.2` at `e9b11ea`; evidence: `docs/smoke/2026-11-12-release-2.3.2.md`. No
media or Windows SCM gate changed.

**v2.4.0 addendum:** exit-qualified model IDs route Chat, Responses, and
Messages exactly to the named exit while sending bare IDs upstream; a gateway
catalog covers all exits and `realm=all` remains WorkBuddy-only. Key allow-lists
match canonical and upstream IDs, and usage records canonical requested models.
WorkBuddy credit packages are now fully paged with used/expired statuses and
official cumulative totals. `make check`, `make race`, and the 12/12 dashboard
JS harness pass. Published as `v2.4.0` at `13260d1`; evidence:
`docs/smoke/2026-11-12-release-2.4.0.md`. No media or Windows SCM gate changed.

**v2.5.0 addendum:** adds Doubao Work as the fifth native provider (cookies/device
import, account pool, affinity, concurrency/cooling, proxy slots, streaming and
non-streaming chat, multi-turn, credits/tasks, opt-in check-in scheduling, and a
desktop check-in probe), plus all-provider `gateway` key binding. Doubao reward
submission still requires desktop eligibility; web-only cookies receive a clear
400 rather than a fabricated success. `make check`, `make race`, and the 13/13
dashboard JS harness pass. Published as `v2.5.0` at `b04750f`; evidence:
`docs/smoke/2026-11-13-release-2.5.0.md`. No media or Windows SCM gate changed.

**v2.6.0 addendum:** Doubao Work can claim completed campaign rewards through
`POST /doubao/tasks/claim`; the dashboard exposes a Claim button for completed
tasks, cached task identifiers are retained, and upstream `biz_error` responses
are surfaced instead of faked as success. `make check`, `make race`, and the
13/13 dashboard JS harness pass. Published as `v2.6.0` at `20bdbd4`; evidence:
`docs/smoke/2026-11-13-release-2.6.0.md`. No media or Windows SCM gate changed.

**v2.6.1 addendum:** documentation-only release marking Doubao Work as a 256K
context, maintenance-only exit. Published as `v2.6.1` at `5f24268`; evidence:
`docs/smoke/2026-11-13-release-2.6.1.md`. No runtime gate changed.

**v2.6.2 addendum:** CodeArts panel OAuth callbacks with an authenticated
`session_id` no longer require Huawei's rewritten `state`; direct browser
callbacks still validate `state`/`ticket_id`. The add-account UI now displays and
copies the authorization link instead of auto-opening it. `make check`,
`make race`, and the 14/14 dashboard JS harness pass. Published as `v2.6.2` at
`c75bfe1`; evidence: `docs/smoke/2026-11-13-release-2.6.2.md`. No media or
Windows SCM gate changed.

**v2.6.3 addendum:** the key card and analytics table now render a CodeArts
realm binding as “CodeArts” instead of “Follow panel”. `make check`, `make race`,
and the 14/14 dashboard JS harness pass. Published as `v2.6.3` at `f70eb9a`;
evidence: `docs/smoke/2026-11-13-release-2.6.3.md`. No media or Windows SCM gate
changed.

**v2.7.0 addendum:** CodeArts usage now settles the cumulative used-credit delta
per request (explicit credit wins; sampling is best effort; concurrent requests
share a high-water mark). API keys support a daily token limit enforced before
concurrency, and both providers harden tool-schema keyword types to avoid
upstream code 11129. `make check`, `make race`, and the 14/14 dashboard JS
harness pass. Published as `v2.7.0` at `c24b744`; evidence:
`docs/smoke/2026-11-13-release-2.7.0.md`. No media or Windows SCM gate changed.

**v2.0.7 addendum:** analytics now has a persistent SQLite rollup keyed by
day/realm/account/model/key. It advances by log offset and is only used when the
analytics view cache is invalid; missing/corrupt data falls back to the scan.
On a local 19.5k-row ledger the first build takes about 0.64s and later reads
take about 3ms. `make check` and `make race` pass.

**v2.8.1 addendum:** Raccoon daily activity now triggers `daily_grant` by
refreshing the login session instead of sending a chat, so it no longer spends
points; failed refreshes persist `refreshed=false` and the dashboard stays
consistent with the bill. `make check`, `make race`, and the 15/15 dashboard JS
harness pass. Published as `v2.8.1` at `4d6a24a`; evidence:
`docs/smoke/2026-11-13-release-2.8.1.md`. No media or Windows SCM gate changed.

**v2.8.2 addendum:** Anthropic Messages MAX (`budget_tokens=31999`), CodeArts
thinking effort, and Raccoon 1017 reasoning efforts now preserve `max`.
Raccoon streaming requests drain and record post-DONE credit after client
disconnect across Chat, Messages, and Responses, with a bounded Responses
drain. The repository is now `main`-only; v1.6.6 is archived as a tag/release.
`make check`, `make race`, and the 15/15 dashboard JS harness pass. Published as
`v2.8.2` at `e35e3fc`; evidence:
`docs/smoke/2026-11-14-release-2.8.2.md`. No media or Windows SCM gate changed.

**v2.8.3 addendum:** Raccoon daily activity now triggers `daily_grant` through
the authenticated web `GET /api/web/office/v3/setting_info` startup request;
token refresh is only used to repair a rejected session before retrying. The
dashboard now reports triggered / failed / not-triggered states instead of
claiming a login refresh grants the reward. `make check`, `make race`, and the
15/15 dashboard JS harness pass. Published as `v2.8.3` at `5363670`; evidence:
`docs/smoke/2026-11-14-release-2.8.3.md`. No media or Windows SCM gate changed.

**v2.8.4 addendum:** provider schedule switches moved to the Automation page;
the account action column was widened; WorkBuddy international activity now
runs `/v2/report`; Raccoon daily activity retries once per four-hour window;
CodeArts browser callbacks accept exact nested `ticket_id` matching while
rejecting the sole-pending fallback. `make check`, `make race`, and the 15/15
dashboard JS harness pass. Published as `v2.8.4` at `af3a1d7`; evidence:
`docs/smoke/2026-11-16-release-2.8.4.md`. No media or Windows SCM gate changed.

**v2.8.5 addendum:** desktop account-table columns were rebalanced so all data
columns fit at 1440px and the action column no longer covers them; between
641–1399px the action column is non-sticky during horizontal scrolling.
`make check`, `make race`, and the 15/15 dashboard JS harness pass. Published as
`v2.8.5` at `30e9c95`; evidence: `docs/smoke/2026-11-16-release-2.8.5.md`. No
media or Windows SCM gate changed.

**v2.8.6 addendum:** account lists now use a complete card layout below
1440px; the card CSS was moved into the active stylesheet after the initial
PR #37 placement in a disabled `media="not all"` block. 1440px+ retains the
desktop table. `make check`, `make race`, and live 1440/820/390px checks for
WorkBuddy 国内 and 国际 pass without horizontal overflow. Published as
`v2.8.6` at `ca5ebaf`; evidence: `docs/smoke/2026-11-16-release-2.8.6.md`. No
media or Windows SCM gate changed.

**v2.8.7 addendum:** WorkBuddy web activity now uses the full 300-prompt
built-in pool, with settings view/save support and selected prompts applied to
web conversation creation and ACP turns. The release workflow now extracts the
current version's CHANGELOG section for GitHub Release notes. `make check`,
`make race`, and the 15/15 dashboard JS harness pass. Published as `v2.8.7` at
`0be783a`; evidence: `docs/smoke/2026-11-16-release-2.8.7.md`. No media or
Windows SCM gate changed.

**v2.8.8 addendum:** the desktop account column is wider and account names,
badges, OAuth, expiry, and device details wrap instead of being clipped; other
data and action columns are unchanged, and `<1440px` keeps the card layout.
`make check`, `make race`, and the 15/15 dashboard JS harness pass. Published as
`v2.8.8` at `726e1de`; evidence: `docs/smoke/2026-11-17-release-2.8.8.md`. No
media or Windows SCM gate changed.

**v2.8.9 addendum:** the WorkBuddy account list now uses the page scrollbar
only; its section cap and table-wrapper vertical overflow are disabled while
horizontal table scrolling remains, and other capped sections are unchanged.
`make check`, `make race`, and the 15/15 dashboard JS harness pass. Published as
`v2.8.9` at `de07b03`; evidence: `docs/smoke/2026-11-18-release-2.8.9.md`. No
media or Windows SCM gate changed.

**v2.8.10 addendum:** WorkBuddy International and CN refresh stale credits in
the background every 30 minutes, one oldest enabled account per tick. TTL is
controlled by `credits_refresh_hours` (default 12h; 0 disables); failed
accounts are parked for six hours and skipped so one broken account cannot
block the queue. `make check`, `make race`, and the 15/15 dashboard JS harness
pass. Published as `v2.8.10` at `2d9390c`; evidence:
`docs/smoke/2026-11-18-release-2.8.10.md`. No media or Windows SCM gate changed.

**v2.8.11 addendum:** `/v1/models` now honors `models_only_available` across
concrete, `all`, and `gateway` scopes: realms with no usable account advertise
no models and PRO-gated models require a paid account. Availability ignores
transient cooldowns/quotas. `make check`, `make race`, and the 15/15 dashboard
JS harness pass. Published as `v2.8.11` at `b0feaf8`; evidence:
`docs/smoke/2026-11-19-release-2.8.11.md`. No media or Windows SCM gate changed.

**v2.8.12 addendum:** CodeArts check-in status is date-aware and the provider
now applies shared account limits (reserve credits, daily tokens/credits,
per-model tokens) during selection with a `guard` view field. `make check`,
`make race`, and the 15/15 dashboard JS harness pass. Published as `v2.8.12` at
`9d84299`; evidence: `docs/smoke/2026-11-20-release-2.8.12.md`. No media or
Windows SCM gate changed.

**v2.8.13 addendum:** WorkBuddy CLI identity is aligned with CodeBuddy
2.185.0 (wire-shape change), and provider scheduling supports independent daily
check-in times with same-day 30-minute retries after failed check-ins for
WorkBuddy, CodeArts, and Doubao. `make check`, `make race`, and the 15/15
dashboard JS harness pass. Published as `v2.8.13` at `5fabb3c`; evidence:
`docs/smoke/2026-11-22-release-2.8.13.md`. No media or Windows SCM gate changed.

**v2.8.14 addendum:** same-day check-in retry interval is configurable per
provider (default 30 minutes, 0 disables), and `/v1/responses` translates flat
function tools and `tool_choice` into the nested Chat Completions shape for
strict upstreams such as Raccoon. `make check`, `make race`, and the 15/15
dashboard JS harness pass. Published as `v2.8.14` at `afbb7a5`; evidence:
`docs/smoke/2026-11-23-release-2.8.14.md`. No media or Windows SCM gate changed.

**v2.8.15 addendum:** CodeArts and Raccoon usage snapshots now read cached
tokens from nested `prompt_tokens_details.cached_tokens` and legacy aliases, so
cache-hit percentages are no longer reported as zero. Historical usage rows are
not backfilled. `make check`, `make race`, and the 15/15 dashboard JS harness
pass. Published as `v2.8.15` at `ad977c9`; evidence:
`docs/smoke/2026-11-23-release-2.8.15.md`. No media or Windows SCM gate changed.

**v2.8.16 addendum:** requests without an explicit session ID now derive prefix
affinity from leading system/developer messages plus the first user across Chat,
Responses, and Messages on WorkBuddy, CodeArts, and Raccoon; derived
conversations above 400 messages rotate within at most 3 accounts, optional
per-model cohorts are supported, models settings expose the routing controls,
and usage rows gain privacy-safe affinity diagnostics. Remaining-usage priority
stays stored but is reported unsupported and disabled. `make check`, `make
race`, and the 16/16 dashboard JS harness pass. Published as `v2.8.16` at
`07401b4`; evidence: `docs/smoke/2026-11-23-release-2.8.16.md`. No media or
Windows SCM gate changed.

**v2.8.17 addendum:** long-conversation routing is now selectable. The default
`cohort` strategy keeps the v2.8.16 fixed-account rotation, while the optional
`partition` strategy enables V1 UID-sorted rank-modulo partitions globally or
per WorkBuddy/CodeArts/Raccoon, with shared page cursors, in-page priorities,
the small-realm sticky guard, and safe group-external fallback. `page_size`
meaning follows the resolved strategy, and the dashboard exposes the new
controls. `make check`, `make race`, and the 16/16 dashboard JS harness pass.
Published as `v2.8.17` at `1c1ee4e`; evidence:
`docs/smoke/2026-11-23-release-2.8.17.md`. No media or Windows SCM gate changed.

**v2.8.18 addendum:** proxy slots now perform real HTTP / HTTPS(CONNECT) /
SOCKS5 exit probing and mihomo port discovery, wired into the production
composition; the panel adds a structured protocol/server/port/credentials form,
stores privacy-safe geo metadata, sanitizes probe errors, and documents the
Docker loopback caveat. Failures stay per slot/candidate and never block saving
or account binding. `make check`, `make race`, and the 17/17 dashboard JS harness
pass. Published as `v2.8.18` at `de86865`; evidence:
`docs/smoke/2026-11-23-release-2.8.18.md`. No media or Windows SCM gate changed.

**v2.8.19 addendum:** proxy slots are now edited as inline structured rows for
protocol, server, port, username, and password, with a masked password and an
expandable raw-URL editor for paths, queries, legacy forms, and special
credentials. Save/test validate all rows, reject duplicate normalized URLs, and
save dirty state before probing. No API, storage, transport, or account-binding
changes. `make check`, `make race`, and the 17/17 dashboard JS harness pass.
Published as `v2.8.19` at `49a4fb6`; evidence:
`docs/smoke/2026-11-24-release-2.8.19.md`. No media or Windows SCM gate changed.

**v2.8.20 addendum:** previously persisted-but-inactive panel settings are now
wired into runtime: per-key model-list filtering, reasoning-effort mapping
(WorkBuddy/CodeArts/Raccoon), global prompt modes applied once after protocol
translation, per-egress transient backoff with fail-open, and WorkBuddy
same-model paid-account fallback after a free-model 429. The v1 realm-wide
restriction hold remains deliberately unsupported and read-only in the panel;
account/model-level 11140 cooldowns are unchanged. `make check`, `make race`,
and the 17/17 dashboard JS harness pass. Published as `v2.8.20` at `d20c217`;
evidence: `docs/smoke/2026-11-24-release-2.8.20.md`. No media or Windows SCM
gate changed.

**v2.8.21 addendum:** after the daily check-in slot, each provider sweeps once
per clock hour and only processes accounts without a successful check-in
stamped for the local day. Auto-disabled or token-expired CodeArts and
WorkBuddy accounts refresh credentials first and can recover; manually
disabled, removed, banned, and task-disabled accounts stay skipped. Retry-zero
cancels queued retries and the hourly sweep, and Raccoon keeps its four-hour
window. `make check`, `make race`, and the 17/17 dashboard JS harness pass.
Published as `v2.8.21` at `74ba686`; evidence:
`docs/smoke/2026-11-24-release-2.8.21.md`. No media or Windows SCM gate changed.

**v2.9.0 addendum:** adds the CodeArts international station (`codearts-intl`)
as a separate provider with an isolated settings key, account folder,
credentials, OAuth (`site=intl`), Agent session JSON import, DPoP refresh, token
quota display, panel card/tab/settings, and realm/API-key bindings. International
chat requests follow the CodeArts Agent 26.11.300 application and TLS
fingerprint (signed header subset, `user_prompt`, separate uTLS ClientHello with
no ALPN and HTTP/1.1). Mainland wire shape, `WB_CODEARTS_OT_SESSION`, credit
quota parsing, and settings remain unchanged; the dual-station ambiguity probe
only runs when the international station is enabled. `make check`, `make race`,
and the 20/20 dashboard JS harness pass. Published as `v2.9.0` at `8a70c74`;
evidence: `docs/smoke/2026-11-25-release-2.9.0.md`. No media or Windows SCM gate
changed.

**v2.9.1 addendum:** the CodeArts international settings section now belongs to
the panel's Providers group instead of falling back to System, and the Providers
group description names it. Dashboard digest and oracle are synchronized.
`make check`, `make race`, and the 20/20 dashboard JS harness pass. Published as
`v2.9.1` at `98babfb`; evidence: `docs/smoke/2026-11-26-release-2.9.1.md`. No
media or Windows SCM gate changed.

**v2.9.2 addendum:** the prefix cache routing settings section now belongs to
the panel's Stability group next to the sticky-key control instead of falling
back to System, and the Stability description mentions prefix caching. A
dashboard regression assertion and the synchronized digest/oracle cover it.
`make check`, `make race`, and the 20/20 dashboard JS harness pass. Published as
`v2.9.2` at `4a14984`; evidence: `docs/smoke/2026-11-26-release-2.9.2.md`. No
media or Windows SCM gate changed.

**v2.9.3 addendum:** adds the built-in negative-space M brand icon for the
browser tab, sidebar, and settings preview when `site_icon` is empty, while a
custom icon still wins; `/favicon.svg` and `/favicon.ico` are now public static
assets with `no-store`, `nosniff`, and GET/HEAD-only semantics. Dashboard
digest/oracle and JS coverage are synchronized. `make check`, `make race`, and
the 21/21 dashboard JS harness pass. Published as `v2.9.3` at `6b7f5f0`;
evidence: `docs/smoke/2026-11-27-release-2.9.3.md`. No media or Windows SCM gate
changed.

**v2.10.0 addendum:** adds the notification center with Telegram, SMTP,
Webhook, and PushPlus channels; account offline/re-login, job failure, low
credit/quota, request-error-rate, account-abnormal, and daily/weekly/monthly
usage-summary monitors; a panel Notifications group; masked persisted secrets;
and 0600 config/state files. Monitors skip when no channel is enabled and use a
persistent 15-minute attempt backoff after failed deliveries. `make check`,
`make race`, and the 22/22 dashboard JS harness pass. Published as `v2.10.0` at
`092ddf4`; evidence: `docs/smoke/2026-11-29-release-2.10.0.md`. No media or
Windows SCM gate changed.

**v2.10.1 addendum:** fixes settings groups with a single visible section (such
as Notifications) collapsing the whole settings page; the content wrapper stays
visible when `page-nav-on` is absent. A dashboard regression assertion and the
synchronized digest/oracle cover it. `make check`, `make race`, and the 22/22
dashboard JS harness pass. Published as `v2.10.1` at `a0ca166`; evidence:
`docs/smoke/2026-11-29-release-2.10.1.md`. No media or Windows SCM gate changed.

**v2.10.2 addendum:** notification titles, bodies, email subjects and test
messages now follow the instance panel language (Chinese / Traditional Chinese /
English), with complete Traditional Chinese copy for account, credit, job,
request-error and usage-summary events; webhook `event`, `severity` and `data`
field names remain English. `make check`, `make race`, and the 22/22 dashboard
JS harness pass. Published as `v2.10.2` at `6e87627`; evidence:
`docs/smoke/2026-11-29-release-2.10.2.md`. No media or Windows SCM gate changed.

**v2.10.3 addendum:** notification text now uses a card-style layout with
separators, full-width Chinese colons, and multi-line usage-summary fields;
Tokens use compact units (万/亿, 萬/億, K/M/B). Webhook machine fields remain
unchanged. `make check`, `make race`, and the 22/22 dashboard JS harness pass.
Published as `v2.10.3` at `390e6fe`; evidence:
`docs/smoke/2026-11-30-release-2.10.3.md`. No media or Windows SCM gate changed.

**v2.10.4 addendum:** WorkBuddy `/v3/config` model promotions are parsed and
applied after catalog merge, so active free/discount promotions are reflected
in `/v1/models` instead of the stale bundled price. Expired/disabled promotions
are ignored, the highest priority wins, and the existing x0.00 placeholder
protection remains for non-promoted models. `make check` and `make race` pass.
Published as `v2.10.4` at `03edbeb`; evidence:
`docs/smoke/2026-12-01-release-2.10.4.md`. No media or Windows SCM gate changed.

**v2.10.5 addendum:** account-abnormal notifications now require a non-empty
`last_error` before treating a non-zero `err_count` as active consecutive
errors, preventing stale CodeArts counters from repeating alerts after a
successful token refresh. Cooling alerts are unchanged. `make check` and
`make race` pass. Published as `v2.10.5` at `1ed53c7`; evidence:
`docs/smoke/2026-12-01-release-2.10.5.md`. No media or Windows SCM gate changed.

**v2.11.0 addendum:** the intl model alias now defaults to `auto` and follows
the raw live `/v3/config` model IDs, so a listed base model is sent verbatim
and a delisted one falls back to `-sg`. Remote catalog credits are the pricing
source of truth, while desktop cache, legacy, and bundled sources retain the
#774 `x0.00` placeholder guard. `make check` and `make race` pass. Published as
`v2.11.0` at `82712b0`; evidence:
`docs/smoke/2026-12-01-release-2.11.0.md`. No media or Windows SCM gate changed.

**v2.12.0 addendum:** merges the P1–P3 stack. CodeArts now tracks per-model
unavailability, treats egress failures as route errors, and exposes configurable
cooldowns. WorkBuddy adds the 11-128 rescue, the opt-in 6004 fallback chain,
and the expiring-credit share cap. New opt-in/default-off surfaces: inbound IP
blacklist, Claude aliases, per-key credit limit, local PNG watermark strip,
stateless MCP, and panel backup/restore. The forwarded-IP parser resolves from
the trusted proxy side, and restore validates settings and bounds decompression.
`make check` and `make race` pass. Published as `v2.12.0` at `623fff8`;
evidence: `docs/smoke/2026-12-01-release-2.12.0.md`. Media additions are
default-off; no Windows SCM gate changed.

**v2.12.1 addendum:** account-abnormal notifications now require two
consecutive errors (or an active cooldown), and transient runtime errors expire
after the ten-minute failure window. Terminal token failures remain visible
even for API-key credentials because `tokenExpired` is excluded from the
transient cleanup. `make check` and `make race` pass. Published as `v2.12.1` at
`5a3b8f6`; evidence: `docs/smoke/2026-12-04-release-2.12.1.md`. No media or
Windows SCM gate changed.

**v2.13.0 addendum:** adds an opt-in WorkBuddy history repetition scrub. When
enabled, repeated short sentences in assistant history are collapsed before
forwarding upstream, while user/tool messages, code blocks, JSON, and tool-call
structures are preserved. The setting defaults off and does not change behavior
unless enabled. `make check` and `make race` pass. Published as `v2.13.0` at
`96cb629`; evidence: `docs/smoke/2026-12-09-release-2.13.0.md`. No media or
Windows SCM gate changed.

**v2.14.0 addendum:** merges the upstream v2.5.0 P4 parity work: opt-in Raccoon
media, Agentic Search, WorkBuddy identity/client headers, read-only MCP credit
tools, stats aliases and pricing estimates, cross-exit fallback with model
translation, image-format conversion, CodeArts 5xx/context/image guards, and a
settings corruption guard. Raccoon media remains off by default;
`web_search_backend=local`, `realm_fallback_chain` is empty, CodeArts estimates
are off, and `stats_model_aliases` is empty. Image conversion is opt-in through
`image_format_policy=auto`. `make check` and `make race` pass. Local 58788 and
US deployments are healthy on `v2.14.0` with 52/40 accounts and schedulers
enabled; local real-account chat smoke passed. Remote chat was not exercised
because the active API key is panel-managed and masked. Raccoon media remains
off, so real media smoke was not run; the official image has no
ImageMagick/ffmpeg, so non-BMP format conversion fails closed with 415 unless
the host installs a converter. `58675` and `58678` remain stopped; DH remains
unreachable. Published as `v2.14.0` at `8a76cb2`; evidence:
`docs/smoke/2026-12-10-release-2.14.0.md`. No Windows SCM gate changed.

## Required signoff

| Role | Name | Date | Result |
| --- | --- | --- | --- |
| Build/reproducibility | evidence | 2026-11-11 | PASS |
| Data migration | evidence | 2026-11-11 | PASS |
| Oracle/parity | evidence | 2026-11-11 | PASS with documented deltas |
| Real-account smoke | evidence | 2026-11-11 | PASS (media waived) |
| Performance | evidence | 2026-11-11 | PASS |
| Security review | evidence | 2026-11-11 | PASS (no reachable vulns; 1 unreachable module finding) |
| Release owner | ayeaaaa | 2026-11-11 | APPROVED final v2.0.0; accepts real Windows SCM gap |
| Release owner | ayeaaaa | 2026-11-11 | APPROVED v2.0.2 patch (dashboard total quota + Raccoon daily activity) |

**v2.15.0 addendum:** upstream v2.7.3 priority parity adds per-model reasoning
effort rules + panel selector, check-in pacing/auth diagnostics/transient retry,
Raccoon desktop UA/admin 502/dynamic scheduling/429 backoff, WorkBuddy bare-500
handling, CodeArts 81011 moderation guard, static catalog updates, usage recent
cap/retention/prune with rollup crash recovery, and legacy completions/request
compatibility. All new settings keep safe defaults; no SQLite main-ledger
migration. `make check` and `make race` pass; release workflow verify/container/
publish pass. Local 58788 and US deployments are healthy on `v2.15.0` with 51/40
accounts and schedulers enabled; local real-account chat smoke passed. Raccoon
accounts on 58788 were already expired before deployment. `58675` and `58678`
remain stopped; DH remains unreachable. Published as `v2.15.0` at `ed9bc32`;
evidence: `docs/smoke/2026-12-16-release-2.15.0.md`. No Windows SCM gate change.

**v2.16.0 addendum:** adds WorkBuddy International daily check-in via
`/v2/billing/meter/daily-checkin`, the `intl_checkin` setting (default on,
fail-closed on corrupt settings), realm-aware `/accounts/checkin` with batch
skip/force/shuffle/checkinpacing, the independent `workbuddy-intl-checkin`
scheduler job, banned/API-key/enterprise exclusions, and panel status/activity
history/i18n. `make check`, `make race`, targeted tests, and a real-account
International check-in smoke passed; release workflow verify/container/publish
passed with 14 assets and bilingual `[2.16.0]` notes. Local `58788` was left on
`v2.15.0` (healthy, 51 accounts) and no deployment was performed. Published as
`v2.16.0` at `22845dd`; evidence:
`docs/smoke/2026-12-17-release-2.16.0.md`. No Windows SCM gate change.

**v2.17.0 addendum:** upstream #103/#106/#158 parity adds response-body timeout
configuration and two-stage retry, WorkBuddy media reserve hard floor, and
real-time cached-credit deduction with `realtime_credit_deduct` (default on),
usage `auto_retry` / `credit_applied` / `credit_source` markers, Raccoon
`ConsumeCredit`, and panel controls/i18n. `make check`, `make race`, targeted
tests, and a real-account free-model chat/settings smoke on the published
binary passed; release workflow verify/container/publish passed with 14 assets
and bilingual `[2.17.0]` notes. Local `58788` remains on `v2.16.0` (healthy,
51 accounts) and no deployment was performed. Published as `v2.17.0` at
`f645852`; evidence: `docs/smoke/2026-12-18-release-2.17.0.md`. No Windows SCM
gate change.

**v2.17.1 addendum:** restores the scheduled `codearts-keepalive` job for
mainland and international CodeArts stations (first run then every 30 minutes,
enabled-gated, skipping disabled/manual/removed accounts) and classifies
`refresh code has expired` / `invalid refresh token` as terminal credential
errors that disable the account and require re-login. `make check`, `make
race`, and CodeArts keepalive/terminal-error tests pass; release workflow
verify/container/publish passed with 14 assets and bilingual `[2.17.1]` notes.
Published binary `/health` smoke returned `2.17.1` with 51 accounts; no live
CodeArts refresh sweep was run because it requires a valid refresh token.
Local `58788` remains on `v2.17.0` (healthy, 51 accounts) and no deployment was
performed. Published as `v2.17.1` at `9cc0adf`; evidence:
`docs/smoke/2026-12-26-release-2.17.1.md`. No Windows SCM gate change.

**v2.18.0 addendum:** merges PR #93 (CodeArts short refresh-token keepalive),
PR #94 (first-priority upstream v2.9.4: Raccoon risk/quota/hourly-limit and
probe-only daily points, WorkBuddy scheduler retirement, 5.13.x identity,
five-layer device tokens, uncertain-refresh replay protection, CodeArts credit
backoff), and PR #95 (per-account transport isolation, `11133` tool/schema
cleanup, WorkBuddy 14018/402 parking and intl 14017 trial activation, Raccoon
thinking-level metadata), plus `desktop_chat_compat` persistence and provider
clock fixes. `make check`, `make race`, and targeted tests pass; release
workflow verify/container/publish passed with 14 assets and bilingual `[2.18.0]`
notes. Published binary `/health`/settings/free-model chat smoke passed against
the real upstream; no live smoke for risk/quota/14017/14018 paths. Local
`58788` remains on `v2.17.1` (healthy, 51 accounts) and no deployment was
performed. Published as `v2.18.0` at `ac1e048`; evidence:
`docs/smoke/2026-12-29-release-2.18.0.md`. No Windows SCM gate change.

**v2.18.1 addendum:** merges PR #96 audit fixes (device-token writes merge fresh
disk state and clone cache state before mutation, stable conversation-seeded
`contextWindowId`, `WB_DESKTOP_CHAT_COMPAT` env precedence and top-level
fallback, OAuth login device-token injection/persistence, strict Raccoon
`daily_point_claim.enabled`, 14017 cleanup and free-model case-insensitivity)
plus the follow-up fixes for clearing copied stale rate errors after 14017
activation. `make check`, `make race`, targeted `-race` tests, and published
binary `/health` + free-model chat smoke passed; release workflow
verify/container/publish passed with 14 assets and bilingual `[2.18.1]` notes.
Local `58788` remains on `v2.17.1` (healthy, 51 accounts) and no deployment was
performed. Published as `v2.18.1` at `ac52fc5`; evidence:
`docs/smoke/2026-12-30-release-2.18.1.md`. No Windows SCM gate change.
