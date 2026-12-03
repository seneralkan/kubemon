# 04 — Blue-green release view

**Status:** done (awaiting commit). B1–B6 implemented; `TestArgoBlueGreenPromote` compiles but has not run yet: it needs a cluster with Argo, so CI runs it (see O1 in 03). Follow-up to Phase 2 in [01-roadmap.md](01-roadmap.md).

**Context:** Phase 2 promised "for blue-green: active and preview service, waiting for promote". Today `rolloutStatus` in `internal/rollout/argo.go` detects the BlueGreen strategy, labels ReplicaSets active, preview or old from `status.blueGreen.activeSelector` / `previewSelector`, reads pre- and post-promotion AnalysisRuns, maps `BlueGreenPause` to phase Paused, and `--logs=new` follows `CurrentHash` (the preview RS). What is missing:

1. "Waiting for promote" is never said explicitly. The TUI only shows `BlueGreen · Paused · paused`.
2. No countdown for `autoPromotionSeconds`. `pauseUntil` only handles `CanaryPauseStep`.
3. `ActiveService` and `PreviewService` are collected but appear only in `-o json`.
4. `trafficBar` returns `""` for BlueGreen, so there is no view of where traffic goes and whether the preview is ready to promote.
5. After promotion the old active RS stays up for `scaleDownDelaySeconds` (default 30s) but is shown only as "old". The rollback window is invisible.
6. The demo and e2e cover canary only; there is one unit test for blue-green.

Effort: S ≈ half a day, M ≈ 1–2 days, L ≈ 3+ days.

---

### B1. Promotion state (S)
- **What it shows:** Whether the rollout is waiting for a manual promote, and when it promotes on its own. New field `RolloutStatus.AwaitingPromotion bool`: true while a pause waits for a manual promote, that is a `BlueGreenPause` condition with no auto-promotion deadline, or an indefinite canary pause step (`CanaryPauseStep` with no duration). For blue-green, `PauseUntil` = `BlueGreenPause` startTime + `spec.strategy.blueGreen.autoPromotionSeconds` when `autoPromotionSeconds` is set.
- **Why others don't show it:** `kubectl argo rollouts get` shows "Paused" with the reason `BlueGreenPause`, but not whether someone has to act or how long until auto promotion. ArgoCD shows "Suspended".
- **Source:** `status.pauseConditions[].{reason,startTime}`, `spec.strategy.blueGreen.{autoPromotionEnabled,autoPromotionSeconds}`.

### B2. Scale-down / rollback window (S)
- **What it shows:** How long the old revision keeps running after promotion, during which a rollback is instant. New field `Revision.ScaleDownAt time.Time`. The UI shows "old 6d8f9c5 scales down in 22s — rollback is instant until then". Applies to canary with traffic routing too.
- **Why others don't show it:** The deadline lives only in a ReplicaSet annotation. No tool turns it into a countdown; the old RS just looks like a leftover.
- **Source:** ReplicaSet annotation `argo-rollouts.argoproj.io/scale-down-deadline` (RFC3339). Argo sets it on the old active RS after promotion (`scaleDownDelaySeconds`) and on the preview RS after an abort (`abortScaleDownDelaySeconds`).

### B3. TUI blue-green lines (S–M)
- **What it shows:** Replaces the empty traffic bar with a service line per service:
  ```
  active  svc/web-active  → 6d8f9c5 #7 4/4 ready
  preview svc/web-preview → 7b4c2e9 #8 2/4 ready
  ```
  and a promotion line:
  - awaiting manual promote: "waiting for promote · preview 4/4 ready", plus the hint `kubectl argo rollouts promote <name> -n <ns>`;
  - auto promote: "promotes in 25s";
  - preview not ready: nothing beyond the ready count.

  A canary paused indefinitely also says "waiting for promote".
- **Why others don't show it:** The Argo plugin lists the services and RS separately; you have to match selector hashes to revisions yourself to see what the preview serves and whether it is ready.
- **Source:** B1, B2, existing `ActiveService` / `PreviewService` and the active/preview revision labels.

### B4. Plain output (S)
- **What it shows:** The header line lists the services and what they point to. "awaiting promotion" or "promotes in Ns" appears in the header and in rollout change lines. Revision lines carry "scales down in Ns" when set.
- **Source:** Same as B3; `internal/ui/plain.go`.

### B5. Demo (S–M)
- **What:** `kubemon demo --blue-green`. The preview RS scales up, one pod is slow to become ready, pre-promotion analysis runs, the rollout pauses for promote, then promotes; the old active keeps running during the scale-down delay and then terminates. With `--fail`, the pre-promotion analysis fails and the rollout aborts.
- **Source:** `internal/demo/demo.go`, `cmd/demo.go`.

### B6. Tests (S)
- **What:** Unit tests for B1 and B2 in `internal/rollout`, renderer tests in `internal/ui`, a demo test. e2e `TestArgoBlueGreen`: a Rollout with `autoPromotionEnabled: false` plus active and preview Services in `e2e/testdata`, promoted by patching the status (clearing `pauseConditions`) the way `kubectl argo rollouts promote` does. Asserts that kubemon prints the waiting-for-promote state and ends Healthy.
- **Note:** e2e needs a cluster with Argo Rollouts installed (see O1 in [03-open-items.md](03-open-items.md)), so it may only run in CI.

---

## Out of scope
- Checking EndpointSlices to prove the services really route to the pods. Stays in [02-developer-insights.md](02-developer-insights.md) as L1.
- `previewReplicaCount` handling beyond showing desired and ready counts.
