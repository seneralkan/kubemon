# kubemon

A command line tool for monitoring kubernetes resources while deploying releases.

![kubemon demo: an Argo canary release with a failing readiness probe, an OOMKilled pod and a passing analysis](docs/demo.gif)

kubemon shows one release live, in a single view:

- **Rollout progress.** Works for Deployments and Argo Rollouts. Canary shows the current step, its weight and pause state. Blue-green shows which revision the active and preview services route to and how ready each is, says when the rollout waits for promote (with the `kubectl argo rollouts promote` command) or counts down to auto-promotion, and after promotion counts down the scale-down delay of the old revision, while rolling back is still instant. A canary paused indefinitely also says it waits for promote. AnalysisRuns (step, background, pre/post-promotion) appear alongside, one line per run: each metric's state (✓ ✗ ? …), latest value, measurements taken out of the planned count (`2/3`, `5/∞`), and any failed, inconclusive or errored measurements with the provider's message. Without RBAC to read `analysisruns.argoproj.io`, kubemon rebuilds each run's phase and its completed metrics from the Rollout's status and Argo's events, and says that metric values are hidden.
- **Pods grouped by revision**, so you can see which pods are new and which are old. Each pod shows a kubectl-accurate status such as `CrashLoopBackOff` or `Init:0/1`, its ready count, restarts with the last termination reason (`OOMKilled, exit 137`), and why it is not ready.
- **Events of the target only**: probe failures, scheduling, back-off, image pulls.
- **Logs of the new revision's pods**, followed as they start. A crashed container's previous logs are fetched automatically.

In the TUI each part sits in its own framed panel, colored by the rollout's phase. A canary shows its steps as a timeline (`● 20% ─ ◉ ‖ 5m ─ ○ analysis ─ ○ 100%`), a countdown for a timed pause, and a bar of the canary's traffic share. Each AnalysisRun gets a card with a sparkline of every metric's measurements. Pods have a dot each (● ready, ◐ starting, ✗ broken, ○ terminating), events an icon for their kind, and log lines with an error or warning level are colored.

It uses watches (informers), not polling, so changes show up as they happen.

## Install

```sh
brew tap seneralkan/tap
brew install --cask kubemon
```

Shell completions for bash, zsh and fish are installed too. Update with `brew upgrade --cask kubemon`.

To build from source (Go 1.27+):

```sh
go install github.com/seneralkan/kubemon@latest
```

## Releasing

Push a tag. GoReleaser then builds macOS and Linux binaries for amd64 and arm64, publishes a GitHub release, and updates `Casks/kubemon.rb` in [seneralkan/homebrew-tap](https://github.com/seneralkan/homebrew-tap):

```sh
git tag v0.1.0 && git push origin v0.1.0
```

One-time setup:

1. `ssh-keygen -t ed25519 -f kubemon-tap -N ""`
2. Add `kubemon-tap.pub` to homebrew-tap as a deploy key with write access.
3. Add `kubemon-tap` (the private key) to this repo as the Actions secret `HOMEBREW_TAP_DEPLOY_KEY`.

Run `make release-snapshot` for a local dry run.

## Try it without a cluster

```sh
kubemon demo          # a simulated Argo canary release, rendered by the real TUI
kubemon demo --fail   # the analysis fails and the rollout is aborted
kubemon demo --blue-green          # a blue-green release instead
kubemon demo --blue-green --fail   # the pre-promotion analysis fails
kubemon demo -o plain --step 300ms
```

The demo walks a `checkout` Rollout from 1.41.0 to 1.42.0:

- a new pod pulls its image, fails its readiness probe twice, then becomes ready
- the canary pauses at 20% weight and a background analysis starts measuring error-rate
- at 50% a second pod is OOMKilled and goes into CrashLoopBackOff; its previous logs show the crash
- the step AnalysisRun measures success-rate and latency-p99 three times each (`--fail`: success-rate fails, the Prometheus query of the background run times out)
- the canary is promoted to 100% and the old pods terminate

With `--blue-green` the preview revision comes up next to the active one (one pod is slow to pass its readiness probe), a pre-promotion analysis checks it, the rollout waits for promote, the active service switches to the new revision and the old one is scaled down after the delay. With `--fail` the pre-promotion analysis fails, the rollout aborts and the preview is scaled down.

## Usage

```sh
# Argo Rollout or Deployment named checkout, in the current context/namespace
kubemon rollout checkout

# be explicit about the kind, follow the new pods' logs
kubemon rollout deploy/checkout -n payments --logs
kubemon rollout rollout/checkout --context prod-eu --logs -c app

# any label selector
kubemon pods -l app=checkout

# CI: plain output, block until done; exit 0 healthy, 1 failed/aborted, 2 timeout
kubemon rollout rollout/checkout -o plain --wait --timeout 20m

# machine-readable NDJSON stream
kubemon rollout checkout -o json
```

All kubectl connection flags work: `--kubeconfig`, `--context`, `-n`, `--as`, and so on. The `KUBECONFIG` variable and in-cluster config work too.

| Flag | Meaning |
|---|---|
| `-o, --output` | `tui` (default on a terminal), `plain` (default otherwise), `json` |
| `--logs[=new\|all]` | follow container logs; bare `--logs` means newest revision only |
| `-c, --container` | only this container's logs |
| `--tail` | lines to show when a log stream starts (20) |
| `-w, --wait`, `--timeout` | exit when the release finishes |
| `--events-since` | also show events from before start (10m) |

TUI keys: `tab` switches panel, `↑/↓` and `pgup/pgdn` scroll, `←/→` pan the panel sideways to read long lines (such as JSON logs), `w` wraps long event and log lines instead, `e` toggles warnings-only events, `q` quits.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | healthy, or not waiting |
| 1 | release degraded, aborted, or target deleted (with `--wait`) |
| 2 | timed out or stopped before the release finished (with `--wait`) |
| 3 | error, e.g. kubeconfig or target not found |

## Development

### Build from source

You need Go 1.27 or newer. An older `go` also works: it downloads the toolchain named in `go.mod` (`GOTOOLCHAIN=auto`). If `GOROOT` is set in your shell, it must point to a Go install that exists, or be unset.

```sh
git clone https://github.com/seneralkan/kubemon.git && cd kubemon
make build              # → ./bin/kubemon, with version info from git
./bin/kubemon version
./bin/kubemon rollout <name> -n <namespace> --context <context>
make install            # optional: installs kubemon into $(go env GOPATH)/bin
```

`bin/`, `dist/` and `completions/` are build output and are git-ignored. Never commit binaries.

### Common tasks

```sh
make help               # list all targets
make test               # unit tests with the race detector
make lint               # golangci-lint (the binary must be built with Go >= 1.27)
make e2e                # end-to-end tests; needs a throwaway kind cluster with Argo Rollouts
make release-snapshot   # dry-run the GoReleaser build into dist/, publishes nothing
make clean
```

CI (`.github/workflows/ci.yml`) runs on every push to `main` and on every pull request:

- vet, unit tests with coverage, and golangci-lint
- an e2e job that creates a kind cluster, installs Argo Rollouts, and runs `./e2e` against the real binary

Layout: `cmd/` holds the CLI. Under `internal/`:

- `kube`: clients
- `model`: plain types
- `watch`: informers and pod status
- `rollout`: Deployment and Argo status, read via the dynamic client
- `logs`: log follower
- `ui`: tui, plain and json output
- `app`: snapshot stream

Plans and the roadmap live in [.claude/plans](.claude/plans/README.md).
