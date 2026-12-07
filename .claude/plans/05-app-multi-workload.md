# 05 — Watch every workload of an ArgoCD app

**Status:** done (approved and shipped 2026-12-07, A1–A3 in one PR). Replaces the first bullet of Phase 5 in [01-roadmap.md](01-roadmap.md) (`kubemon app <argocd-app>`); the sync/health bullet of Phase 5 stays open.

**Context:** kubemon watches one target at a time. `app.Stream` (`internal/app/stream.go:28`) builds one `watch.Watcher` for one namespace + selector (`stream.go:58`) and at most one `rollout.Source` (`Config`, `stream.go:16-24`), and emits one `model.Snapshot` with a single `Target` (`internal/model/model.go:199`). An ArgoCD app such as `tgo-store-integration-service` (prod) ships one Argo Rollout plus several Deployments; today the developer runs one `kubemon rollout` per workload and guesses which one to look at.

Effort: S ≈ half a day, M ≈ 1–2 days, L ≈ 3+ days.

## Requirements
- `kubemon app NAME` finds every Deployment and Argo Rollout of ArgoCD app NAME in the namespace (`-n` / current context) without access to the `argocd` namespace.
- One view for all of them: an overview line per workload, plus the existing full single-target view for the selected one.
- All workloads are listed; rolling-out or not-Healthy ones sort first and are highlighted. A broken but unchanged Deployment stays visible.
- `--wait`: 0 when all are Healthy, 1 as soon as any is Degraded/Aborted, 2 on timeout. Plain and `-o json` work for CI.
- One set of namespace informers for the whole app, not one per workload.
- `kubemon demo --app` shows it without a cluster.

## Decisions (made by the user, not reopened)
1. **Group by ArgoCD app name:** new command `kubemon app <name>`; namespace via `-n` or the current context.
2. **TUI layout:** an overview panel on top, one line per workload (kind, name, phase, canary step/weight or blue-green state, ready count, worst problem). Below it the existing view (rollout progress, analysis, revisions, pods, events, logs) for the selected workload. The workload that changed or broke most recently comes forward.
3. **Scope:** list all workloads; rolling-out (new revision) or not-Healthy ones sort first and are highlighted. `--wait` exit codes as above.

---

## Design

### D1. Discovery: which workloads belong to the app
ArgoCD often runs in another cluster, and developers rarely can read `applications.argoproj.io`. So discovery reads the workloads themselves: list Deployments and Rollouts in the namespace (no label selector, because annotations cannot be selected) and keep those that match one of these, in this order:

| Tracking method | Matches when | Reported as |
|---|---|---|
| Label (classic default) | `metadata.labels[<key>]` = NAME, key `app.kubernetes.io/instance` or `--label-key` | `label app.kubernetes.io/instance=NAME` |
| Annotation (newer default) | `argocd.argoproj.io/tracking-id` parses as `<app>:<group>/<kind>:<ns>/<name>`, `<app>` = NAME, and group/kind/ns/name equal the object's own (ArgoCD does the same check, so a copied manifest is not claimed) | `annotation tracking-id NAME` |
| Annotation+label | either of the above | the one that matched |

- **Prefixed app names.** With apps in any namespace ArgoCD writes `<app-namespace>_<app>` into the label and the tracking id. A value matches NAME exactly or as `*_NAME`. If both forms are present with different prefixes, keep the exact match, else fail and list the prefixed names. The header and the first plain line say what matched, e.g. `matched 4 workloads by annotation tracking-id argocd_tgo-store-integration-service`.
- **Optional Application CR.** `--argocd-namespace NS` (default `argocd`): kubemon tries one `get applications.argoproj.io/NAME -n NS`. If it is allowed and found, `status.resources` entries with kind Deployment or Rollout in the watched namespace are the set (matching above is skipped), and resources in other namespaces are counted in the header (`3 resources in other namespaces not watched`). NotFound, Forbidden or a missing CRD fall back silently to label/annotation matching. The CR is not watched in this plan; sync/health stays in Phase 5.
- **Escape hatch.** `-l SELECTOR` replaces matching with a label selector over Deployments and Rollouts (for custom tracking or no ArgoCD at all).
- **Zero matches.** Exit 3 with an error that lists candidates from the same lists: distinct instance-label values and tracking-id app names in the namespace, names containing NAME first, at most 10. Example: `no Deployment or Rollout of app "tgo-store" in namespace prod; apps seen here: tgo-store-integration-service (4), tgo-store-api (2)`.
- **workloadRef.** A Deployment named in a matched Rollout's `spec.workloadRef` is shown once, as part of that Rollout's row (not its own row). If it still has ready replicas (progressive migration), the Rollout's problem column says `workloadRef deploy/X still runs N pods`.
- **Churn during sync.** Matching re-runs on every snapshot against the shared Deployment/Rollout listers (cheap, in memory). A new match gets a row and counts as changed; a deleted one disappears from the next snapshot, plain prints `workload removed: Deployment/x`. If every workload is gone, the app snapshot is Degraded with `no workloads left` (same as a deleted target today, exit 1 with `--wait`).

Pure matching code goes in a new `internal/argocd` package (`track.go`: `ParseTrackingID`, `Match(obj metav1.Object, kind string, m Matcher) (how string, ok bool)`, `Candidates`). No Kubernetes clients there, so it is table-testable.

### D2. Architecture: one informer set, filtered per workload in memory
```
                  ┌─ pods, replicasets (namespace, no selector) ─┐
watch.Watcher ────┤  events (namespace)                          │
rollout.Shared ───┤  deployments, rollouts, analysisruns (ns)    ├─► app.StreamApp ─► model.AppSnapshot
                  └──────────────────────────────────────────────┘     (per tick: match → attribute → status → summary → order)
```
- **Watcher.** `watch.New(c, ns, "", related)` (`internal/watch/watcher.go:44`) already gives namespace-wide pods and ReplicaSets with selector `""`. Two changes: (a) `concerns` (`watcher.go:141`) treats every cached pod/RS as relevant, which in a namespace-wide watcher wakes on every pod event in the namespace; add `watch.Options{ConcernsOnlyRelated bool}` so the caller's `related` decides alone; (b) pod/RS add/update handlers call `notify` only when the object's controller is in the current set of attributed owners (an `atomic.Pointer[map[types.UID]bool]` refreshed each tick). `checkAccess` (`watcher.go:113`) is unchanged.
- **Shared sources.** New `rollout.Shared` in `internal/rollout/shared.go`: one namespace-scoped `SharedInformerFactory` for Deployments and one `DynamicSharedInformerFactory` for Rollouts and AnalysisRuns, with the same RBAC probes as `deploymentSource.Start` (`internal/rollout/deployment.go:42`) and `rolloutSource.Start` (`internal/rollout/argo.go:111`), but without the `metadata.name` field selector. `Shared.Status(w Workload, rs, pods, events)` calls the existing pure `deploymentStatus` (`deployment.go:81`) and `rolloutStatus` (`argo.go:191`) plus the `eventAnalyses` fallback, so status logic is not duplicated. Selector resolution for a workloadRef Rollout reads the shared Deployment lister instead of the GET in `workloadRefSelector` (`argo.go:85`). The single-target sources stay as they are.
- **Attribution by owner, not selector.** Selectors of different workloads can overlap. Chain: pod → controller ReplicaSet (owner ref) → controller Deployment/Rollout UID, using `ownedBy` (`internal/rollout/rollout.go:152`). `model.Pod` gets `ReplicaSet string \`json:"replicaSet,omitempty"\`` filled in `watch.ConvertPod` (`internal/watch/pod.go:26`); pods without an attributed owner are ignored. Revisions already use `ownedBy`, so they are correct on a namespace-wide RS list.
- **Events per workload.** Each workload's `related` set = its name, `AnalysisRun`/`Experiment` names with prefix `<name>-` (as `targetRelated`, `stream.go:49`), and the names of its pods/RSs ever seen (the `seen` map, `stream.go:71`, kept per workload).
- **Stream.** New `app.StreamApp(ctx, AppConfig) (<-chan model.AppSnapshot, error)` in `internal/app/group.go`. The debounce/notify loop of `Stream` (`stream.go:68-103`) moves into a generic helper `loop[T](ctx, changed, debounce, build func() T, out chan T)` used by both; `Send` (`stream.go:108`) becomes `Send[T any](out chan T, v T)`. `Stream`'s behaviour and `stream_test.go` stay unchanged. Latest-wins and the 150ms debounce carry over: one goroutine builds the whole `AppSnapshot` per tick.
- **Cost.** Namespace-wide pod/RS caches cost memory in a busy namespace. Mitigation: `SetTransform` on the pod and RS informers drops `managedFields` and unused spec fields; document it.

### D3. Model
New in `internal/model/app.go`:
```go
type AppSnapshot struct {
    Time      time.Time          `json:"time,omitzero"`
    App       string             `json:"app"`
    Namespace string             `json:"namespace"`
    MatchedBy string             `json:"matchedBy"`           // "annotation tracking-id argocd_x", "label …", "Application status", "selector …"
    Notes     []string           `json:"notes,omitempty"`     // "rollouts.argoproj.io forbidden: Rollouts not shown", "3 resources in other namespaces"
    Workloads []WorkloadSnapshot `json:"workloads"`           // in display order (D5)
}
type WorkloadSnapshot struct {
    Summary  WorkloadSummary `json:"summary"`
    Snapshot Snapshot        `json:"snapshot"`                // the existing single-target snapshot, Target = this workload
}
type WorkloadSummary struct {
    Key       string    `json:"key"`                          // "Rollout/web", stable identity for selection
    Phase     string    `json:"phase"`
    State     string    `json:"state,omitempty"`              // "step 3/8 · 40%", "preview 4/4 · waiting for promote", "rolling 2/4"
    Ready     int32     `json:"ready"`
    Desired   int32     `json:"desired"`
    Restarts  int32     `json:"restarts"`
    Problem   string    `json:"problem,omitempty"`            // worst problem, D4
    Severity  int       `json:"severity"`                     // 0 ok … 3 failed
    Changed   bool      `json:"changed,omitempty"`            // new revision or spec change seen in this session
    ChangedAt time.Time `json:"changedAt,omitzero"`           // last attention-worthy change, D5
}
func (a AppSnapshot) Outcome() (done, failed bool)            // D7
```
`problem` moves from `internal/ui/format.go:161` to `model.PodProblem` so the stream can compute summaries; the UI keeps calling it.

### D4. Per-workload summary (`internal/app/summary.go`)
- **Phase / ready / desired:** from `RolloutStatus` (`model.go:148`).
- **State:** canary `step N/M · W%` (+ `paused` / `waiting for promote` from `AwaitingPromotion`); blue-green `active <hash> · preview R/D ready` + `waiting for promote` / `promotes in Ns`; Deployment `rolling U/D` while Progressing.
- **Restarts:** sum over the workload's pods.
- **Worst problem**, first that applies: Aborted/Degraded message → failed analysis (`Analysis.Phase` Failed/Error) → pod problem with highest `podSeverity` (CrashLoopBackOff, ImagePullBackOff, OOMKilled, …) with `×N pods` → waiting for promote → not-ready pods (`2 pods not ready`) → empty.
- **Changed:** true once `CurrentHash` differs from the one seen in the first snapshot, or `Generation` rose. Kept in stream state per `Key`.
- **ChangedAt:** set when, compared with the previous tick, `CurrentHash` changes, `Phase` changes, or `Severity` rises. Not on ready-count changes, so the order does not jitter while pods come up.

### D5. Ordering and selection
- **Order:** group A = `Changed` or `Phase != Healthy` or `Severity > 0`; group B = the rest. A before B. Inside A: `ChangedAt` newest first, then higher `Severity`, then `Key`. Inside B: Rollouts first, then `Key`. Group A rows are highlighted (phase color, bold); B rows dim.
- **Selection key: overview is a focusable panel, plus `[` / `]`.** `↑`/`↓` already scroll the focused panel (`internal/ui/tui.go:172-175`), and `tab` cycles focus (`tui.go:160`). Making the overview the first focus stop keeps one rule ("arrows act on the focused panel") and it is focused at start, so `↑`/`↓` select immediately. `[` / `]` select previous/next from any panel, so reading logs does not need `tab` round trips. Neither key is bound today (`tui.go:156-182`).
- **Stability:** the TUI stores the selected `Key`, not an index. Re-ordering moves the cursor with the row. Until the user selects manually, the TUI is in follow mode: the selection is the top row, so the workload that changed or broke last comes forward on its own. A manual selection pins it; `f` returns to follow mode. Footer shows `following` or `pinned`. If the pinned workload disappears, follow mode resumes.
- **Overview height:** `min(len(workloads), 8)` rows, scrollable when focused; the rest goes to the existing `heights` split (`tui.go:312`).

### D6. UI
- **TUI** (`internal/ui/tui.go`): `tuiModel` (`tui.go:89`) gets `app *model.AppSnapshot`, `selected string`, `follow bool`, and per-key `eventTracker`s (`format.go:221`). On each app snapshot `m.snap` points to the selected workload's `Snapshot`, so `header` (`tui.go:336`) and `panels` (`tui.go:451`) render unchanged. The overview box is drawn above the header and is a focus stop outside the `scroll [3]int` panel arrays (`tui.go:99`), as a sentinel focus index. On a selection change the per-panel scroll resets, logs are filtered to the selected workload's pods, and the selection is reported back (D8). Final summary (`runTUI`, `tui.go:81`) prints one line per workload.
- **Plain** (`internal/ui/plain.go`): header lists every workload once, then the existing change lines (`rolloutChanges`, `revisionChanges`, `podChanges`, events) per workload, each prefixed with `[ro/web]` / `[deploy/api]`. Log lines: `[deploy/api] [pod/container] text`, workload found by pod name in the latest app snapshot. `final` prints one `summary` line per workload and an `app` line: `final app tgo-store-integration-service: Degraded · 3/4 Healthy · worst deploy/consumer CrashLoopBackOff`.
- **JSON** (`internal/ui/json.go`): new record type next to `snapshot` and `log` (`jsonRecord`, `json.go:15`): `{"type":"app","app":{…AppSnapshot…}}` per tick; log records gain `"workload":"Deployment/api"`. Single-target output does not change.
- **Plumbing:** `ui.Input` (`internal/ui/ui.go:35`) gets `Apps <-chan model.AppSnapshot`; `pump` (`ui.go:85`) becomes generic over the snapshot type so latest-wins and the final flush work the same. `ui.Options` gets `OnSelect func(key string)`.

### D7. `--wait`
`AppSnapshot.Outcome()`: failed when any workload's `Rollout.Failed()` (`model.go:194`); done when there is at least one workload and all are `Done()` (`model.go:191`). `cmd` stops on the first terminal outcome exactly like `run` (`cmd/run.go:110`), exit codes from `cmd/run.go:24-27`: 0 all Healthy, 1 any Degraded/Aborted (stderr names it: `release failed: deploy/consumer Degraded: progress deadline exceeded`), 2 timeout or stopped. A crash-looping Deployment that never reaches Degraded keeps the wait open until timeout (2), as `rollout --wait` does today.

### D8. Logs
Same `logs.Follower` (`internal/logs/logs.go:118` `Sync` already stops streams of pods no longer listed), same 20-pod cap (`maxLogPods`, `cmd/run.go:210`) across the whole app.
- TUI: `--logs` / `--logs=new` follows the selected workload's new revision (`CurrentHash`), `--logs=all` all its pods. `OnSelect` sends the key to the tee goroutine, which re-runs `Sync` with the new set.
- Plain/JSON (no selection): new-revision pods of group-A workloads in display order until 20 pods; `--logs=all` takes all pods in display order. When pods are left out, one line says so (`logs: following 20 of 31 pods`).

### D9. RBAC
`get`/`list`/`watch` in the namespace on:

| Resource | `app` needs it | When missing |
|---|---|---|
| `pods`, `replicasets`, `events` | always (namespace-wide, no selector) | stop with the existing `checkAccess` message |
| `deployments` | always (list for discovery) | stop: `not allowed to list deployments …` |
| `rollouts.argoproj.io` | list for discovery | Forbidden: continue with Deployments, note `Rollouts not shown: forbidden`; CRD missing: silent |
| `analysisruns.argoproj.io` | metric values | events fallback, as today |
| `applications.argoproj.io` (`get`, ArgoCD namespace) | optional | silent fallback to labels/annotations |
| `pods/log` (`get`) | `--logs` | as today |

The README Permissions section (`README.md:166`) gets an `app` column or a paragraph saying the same list is needed namespace-wide.

---

## Implementation steps

### Phase A1 — discovery, stream, plain/JSON, `--wait` (L)
1. `internal/argocd/track.go` + `track_test.go`: tracking-id parser, `Match` (label, custom key, annotation, `*_NAME` prefix), `Candidates`.
2. `internal/model/app.go`: `AppSnapshot`, `WorkloadSnapshot`, `WorkloadSummary`, `Outcome`; `model.Pod.ReplicaSet`; move `problem` → `model.PodProblem`.
3. `internal/watch/pod.go`: fill `Pod.ReplicaSet` from the controller owner ref. `internal/watch/watcher.go`: `Options{ConcernsOnlyRelated}`, owner-filtered notify, `SetTransform`.
4. `internal/rollout/shared.go` + tests: shared listers, `Workloads()` (Deployments + Rollouts, workloadRef folding), `Status(Workload, …)` on the existing pure functions.
5. `internal/app/group.go`, `summary.go`, `order.go` + tests; extract the generic debounce loop and `Send[T]` from `stream.go`.
6. `internal/ui`: generic `pump`, `Input.Apps`, plain app renderer (`plain_app.go`), JSON `app` record.
7. `cmd/app.go`: `kubemon app NAME [-l SEL] [--label-key K] [--argocd-namespace NS]` with `addRunFlags`; `runApp` beside `run` in `cmd/run.go`, sharing `start`/`stopped`; `appLogPods`.
8. `e2e/testdata/app.yaml` + `e2e/app_test.go` (see Verification).

### Phase A2 — TUI overview and selection (M)
1. `internal/ui/tui.go`: overview box, focus stop, `[`/`]`, `f`, follow/pinned, per-workload event trackers, log filtering, `OnSelect`; footer keys.
2. `internal/ui/widgets.go`: `overviewLine(WorkloadSummary, width)` (kind badge, name, phase badge, state, `R/D`, restarts, problem, `●` for changed).
3. `cmd/run.go`: `OnSelect` → follower re-sync.

### Phase A3 — demo and docs (M)
1. `internal/demo`: `Options.App`; `PlayApp` emits `AppSnapshot`s. Script: Rollout `checkout` canary 1.41→1.42 (reuses the canary script), Deployment `checkout-worker` rolls 2→2 new pods fine, Deployment `checkout-consumer` unchanged and Healthy until mid-script, then one pod OOMKills into CrashLoopBackOff (comes forward), Deployment `checkout-cron-api` stays Healthy (stays at the bottom). With `--fail` the canary aborts.
2. `cmd/demo.go`: `--app` flag (flags at `cmd/demo.go:41-44`).
3. README: `kubemon app` in Usage and Supported targets, TUI keys (`README.md:146`), exit codes note, Permissions (`README.md:166`), demo (`README.md:90`). `docs/index.html`: a "Whole app" section next to `#canary` / `#blue-green`, and the demo list.
4. `01-roadmap.md` Phase 5: mark the `kubemon app` bullet as done by this plan; this README table: status update.

## Acceptance criteria
**A1**
- `track_test.go` table: label default key, `--label-key`, tracking-id exact, `argocd_NAME` prefix, tracking-id whose kind/name does not match the object (rejected), core-group id `app:/Service:ns/x` (ignored kind), malformed id, name that is a prefix of another app (`tgo-store` vs `tgo-store-integration-service`: no match).
- Shared-source test on fake clients: one Rollout with workloadRef to Deployment `api`, plus Deployments `api` and `worker` with overlapping pod selectors → two workloads (`Rollout/…`, `Deployment/worker`), each pod attributed to exactly one by owner chain.
- Order test: Healthy-unchanged Deployment with a CrashLoopBackOff pod sorts into group A; a workload whose only change is ready count does not move; newest `ChangedAt` first.
- `Outcome` table: all Healthy → done; one Degraded among Progressing → failed; Aborted Rollout → failed; zero workloads → not done.
- `stream_test.go` unchanged and green; a new `group_test.go` drives two workloads through `StreamApp` on fake clients and sees a new Deployment appear and one disappear.
- `kubemon app nope` in a namespace with apps prints the candidate list and exits 3.
- Plain golden test: every change line carries a `[kind/name]` prefix; final prints one line per workload plus the `final app` line. JSON test: records have `type` `app` and lowerCamel keys, logs carry `workload`.
- e2e (`e2e/app_test.go`): `TestAppWaitHealthy` exit 0; `TestAppDegraded` exit 1 naming the Deployment; `TestAppNoMatch` exit 3 with candidates.

**A2**
- `tui_test.go`: overview shows one line per workload with phase/state/ready/problem; `]` changes the detail view to the next workload; a re-order keeps the pinned workload selected; in follow mode a newly broken workload becomes selected; `f` toggles; overview fits in 8 rows at 24 lines height.
- `run_test.go`: `appLogPods` picks the selected workload's `CurrentHash` pods, caps at 20 across workloads, and switches on select.

**A3**
- `demo_test.go`: `TestAppScript` sees the consumer Deployment go into group A when it starts crash-looping, the canary reach Healthy, and `Outcome` done (failed with `--fail`).
- `kubemon demo --app -o plain --step 50ms` exits 0 and prints `[deploy/checkout-consumer]` and `CrashLoopBackOff`.
- README Permissions and TUI keys list the new entries; `docs/index.html` has the section.

## Risks and mitigations
| Risk | Mitigation |
|---|---|
| Namespace-wide pod/RS informers in a large shared prod namespace (memory, wakeups) | `SetTransform` to slim objects; owner-filtered notify; debounce unchanged; note in README |
| App name in tracking differs from what the user typed (`ns_app`, ApplicationSet-generated names) | `*_NAME` match, `MatchedBy` shown, candidate list on zero matches, `-l` escape hatch |
| Label tracking with a custom `application.instanceLabelKey` | `--label-key`; annotation tracking checked anyway |
| `--wait` before ArgoCD has synced: everything Healthy → exit 0 at once | Same as `rollout --wait` today; documented; see open question 1 |
| Selection jumps while the user reads | Follow mode only until the first manual select; pinned afterwards; `ChangedAt` ignores ready-count noise |
| Breaking the single-target path while generalizing `Stream`/`pump` | Generic helper extracted first with existing tests green before any new code; `rollout`/`pods` output byte-identical in plain golden tests |
| Rollouts forbidden but present | Explicit note in header/plain, not silent |
| Overlapping selectors double-count pods | Owner-reference attribution only |

## Verification
- `go test ./...`, `go vet ./...`, `go vet -tags e2e ./e2e/...`, golangci-lint in CI.
- e2e only on a throwaway kind cluster (the guard in `e2e/main_test.go:82` refuses non-`kind-` contexts; never a company cluster). `e2e/testdata/app.yaml` renders, in the test namespace: Rollout `web` (canary, `rollout.yaml` style), Deployments `api` and `worker` with label `app.kubernetes.io/instance: shop`, and Deployment `cron` with only the annotation `argocd.argoproj.io/tracking-id: shop:apps/Deployment:{{ns}}/cron`, plus an unrelated Deployment `other` (instance `shop-other`) that must not appear. No ArgoCD installed. Rollout tests use `requireArgo` (`e2e/main_test.go:229`); a Deployment-only variant runs without Argo.
  - `TestAppWaitHealthy`: patch images of `web` and `api`, `kubemon app shop -o plain --wait` → exit 0, output lists 4 workloads, not `other`.
  - `TestAppDegraded`: `worker` with a bad image and `progressDeadlineSeconds: 10` → exit 1, stderr names `deploy/worker`.
  - `TestAppNoMatch`: `kubemon app shp` → exit 3, stderr lists `shop`.
- CI: the existing e2e job (`.github/workflows/ci.yml:31`) runs them; no workflow change expected.
- Manual: `kubemon demo --app` in the TUI, check `↑`/`↓`, `[`/`]`, `f`, `tab`, logs switching.

## Open questions (answered 2026-12-07)
All three answered with the default proposal: no change required for `--wait`; crash-looping without Degraded waits until timeout; Application CR read from `argocd` by default with silent fallback.

1. Should `app --wait` require at least one workload to change (new revision) before it can exit 0, to avoid a false success when run right after a commit but before ArgoCD syncs? Default proposal: no (same as `rollout --wait`), add `--wait-for-change` later if needed.
2. Should a Deployment whose pods crash-loop but that has not reached `ProgressDeadlineExceeded` fail `--wait` early (exit 1) in app mode? Default proposal: no, keep phase-based semantics identical to `rollout`.
3. Default for `--argocd-namespace` is `argocd`; does the team's ArgoCD use another namespace, or should the CR read be off unless the flag is given (one fewer API call, no Forbidden in audit logs)?

## Deviations from the plan (implementation notes)
- Pod/ReplicaSet notify filtering is done with `Watcher.Wake` (a filter over controller UIDs refreshed every snapshot), not `watch.Options`. `SetTransform` to slim cached objects was not added.
- `problem` stays in `internal/ui`; only the "bad status" list moved to `model.BadStatus`, which is all the summary needs. Summary problems use the pod status (`CrashLoopBackOff (2 pods)`), not the container message.
- `WorkloadSummary.Changed` is also set when a workload is first seen mid-release (pods of two revisions, not Healthy), so starting kubemon after the release began still marks it.
- `AppSnapshot` has an aggregate `Phase`; `Outcome()` reads it. Zero workloads after there were some is `Degraded` with the note `no workloads left`.
- The workloadRef hint "`deploy/X still runs N pods`" was not implemented; the folded Deployment's pods are not shown.
- With the Application object, the workload set is read once at start; workloads added to the app later need a restart (label/annotation matching re-runs every snapshot).
- The "logs: following 20 of 31 pods" line was not added.
