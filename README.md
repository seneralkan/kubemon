<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/logo-dark.svg">
    <img src="docs/logo.svg" width="112" alt="kubemon logo: a filled dot and a ring">
  </picture>
</p>

<h1 align="center">kubemon</h1>

<p align="center">
  <strong>Watch one Kubernetes release, not the whole cluster.</strong><br>
  Rollout progress, pods by revision, events, logs and analysis for a Deployment, an Argo Rollout or every workload of an ArgoCD app, live in your terminal, and in a compact form your AI agent can read.
</p>

<p align="center">
  <a href="https://github.com/seneralkan/kubemon/releases/latest"><img src="https://img.shields.io/github/v/release/seneralkan/kubemon?color=1f8a4c" alt="Latest release"></a>
  <a href="https://github.com/seneralkan/kubemon/actions/workflows/ci.yml"><img src="https://github.com/seneralkan/kubemon/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/seneralkan/kubemon?color=1f8a4c" alt="MIT License"></a>
  <a href="https://seneralkan.github.io/kubemon/"><img src="https://img.shields.io/badge/website-seneralkan.github.io%2Fkubemon-1f8a4c" alt="Website"></a>
</p>

![kubemon demo: an Argo canary release with a failing readiness probe, an OOMKilled pod and a passing analysis](docs/demo.gif)

During a deploy you want to know whether your change works. Is the new pod ready, and if not, why not? Why did it crash? Is the analysis passing? Is the rollout waiting for you to promote it? The answers are spread across `kubectl get`, `kubectl describe`, `kubectl logs --previous`, `kubectl get events` and the Argo Rollouts plugin. kubemon follows a single release from its first new pod to its last old one and shows all of it in one view. When an app ships several workloads, `kubemon app` watches all of them together. It uses watches (informers), not polling, so changes show up as they happen.

```sh
brew install --cask seneralkan/tap/kubemon
kubemon demo                  # see it work, no cluster needed
kubemon rollout checkout      # watch a real release
kubemon app checkout          # or every workload of an ArgoCD app at once
kubemon rollout checkout -o toon --wait   # what an AI agent runs: one compact answer when it ends
```

## Contents

- [What it shows](#what-it-shows)
  - [A whole ArgoCD app](#a-whole-argocd-app)
- [Install](#install)
- [Try it without a cluster](#try-it-without-a-cluster)
- [Usage](#usage)
- [For AI agents](#for-ai-agents)
- [Security and safety with AI agents](#security-and-safety-with-ai-agents)
- [Permissions](#permissions)
- [Development](#development)

## What it shows

### Canary releases

- The current step and its weight. In the TUI the steps are a timeline, `● 20% ─ ◉ ‖ 5m ─ ○ analysis ─ ○ 100%`, next to a bar of the canary's traffic share.
- A countdown for a timed pause. A pause without a duration says it is waiting for promote and shows the `kubectl argo rollouts promote` command.
- The canary and stable revisions with their ready counts, and the canary becoming stable at the end.

### Blue-green releases

- Which revision the active and preview services route to, and how ready each revision is.
- Whether the rollout is waiting for promote, with the command, or counting down to auto-promotion (`promotes in 25s`).
- After promotion, a countdown to the old revision's scale-down: `scales down in 22s · rollback is instant until then`.

### Analysis

- Every AnalysisRun of the release: step, background, pre-promotion and post-promotion.
- For each metric: its state (✓ ✗ ? …), latest value, measurements done out of the planned count (`2/3`, `5/∞`), and any failed, inconclusive or errored measurements with the provider's message.
- In the TUI each run gets a card with a sparkline of every metric's measurements.
- Without RBAC to read `analysisruns.argoproj.io`, kubemon rebuilds each run's phase and completed metrics from the Rollout's status and Argo's events, and says that metric values are hidden.

### A whole ArgoCD app

An app often ships more than one workload: a Rollout for the API and Deployments for workers, consumers and crons. `kubemon app NAME` watches all of them in one view:

- One line per workload on top: phase, canary step and weight or blue-green preview state, ready count, restarts and the worst problem (`CrashLoopBackOff (1 pod)`, `waiting for promote`, a failed analysis).
- The workloads being released, or not healthy, come first, the most recent change on top. A Deployment that is not part of the release but starts crash-looping during it comes forward too. The quiet rest stays below, dimmed.
- Below, the full release view of the selected workload. It follows the top row until you pick one.
- Workloads are found from what ArgoCD writes on them, the `app.kubernetes.io/instance` label or the `argocd.argoproj.io/tracking-id` annotation, so no access to ArgoCD is needed. When the Application object can be read, its resource list is used. A Deployment that a Rollout takes over through `spec.workloadRef` is shown as part of that Rollout.

### Pods, events and logs

- **Pods grouped by revision**, so you can see which pods are new and which are old. Each pod shows a kubectl-accurate status such as `CrashLoopBackOff` or `Init:0/1`, its ready count, restarts with the last termination reason (`OOMKilled, exit 137`), and why it is not ready.
- **Events of the target only**: probe failures, scheduling, back-off and image pulls, without the rest of the namespace.
- **Logs of the new revision's pods**, followed as each pod starts. A crashed container's previous logs are fetched automatically.

In the TUI each part sits in its own framed panel, colored by the rollout's phase. Pods have a dot each (● ready, ◐ starting, ✗ broken, ○ terminating), events an icon for their kind, and log lines with an error or warning level are colored.

### Supported targets

- Deployments (`RollingUpdate`, `Recreate`)
- Argo Rollouts, canary and blue-green, including Rollouts that reference a Deployment through `spec.workloadRef`
- Any set of pods by label selector (`kubemon pods -l ...`)
- Every Deployment and Rollout of an ArgoCD app (`kubemon app NAME`)

## Install

```sh
brew install --cask seneralkan/tap/kubemon
```

macOS and Linux, amd64 and arm64. Shell completions for bash, zsh and fish are installed too. Update with `brew upgrade --cask kubemon`.

Prebuilt archives are on the [releases page](https://github.com/seneralkan/kubemon/releases). To build from source (Go 1.27+):

```sh
go install github.com/seneralkan/kubemon@latest
```

## Try it without a cluster

`kubemon demo` plays a scripted Argo release through the real UI:

```sh
kubemon demo                       # canary release in the TUI
kubemon demo --fail                # the analysis fails and the rollout is aborted
kubemon demo --blue-green          # blue-green release
kubemon demo --blue-green --fail   # the pre-promotion analysis fails
kubemon demo --app                 # the canary as one workload of an ArgoCD app, next to three Deployments
kubemon demo -o plain --step 300ms # plain text, faster
```

The canary demo walks a `checkout` Rollout from 1.41.0 to 1.42.0:

- a new pod pulls its image, fails its readiness probe twice, then becomes ready
- the canary pauses at 20% weight and a background analysis starts measuring error-rate
- at 50% a second pod is OOMKilled and goes into CrashLoopBackOff; its previous logs show the crash
- the step AnalysisRun measures success-rate and latency-p99 three times each
- the canary is promoted to 100% and the old pods terminate

With `--fail`, success-rate fails, the Prometheus query of the background run times out, and the rollout is aborted.

With `--blue-green`, the preview revision comes up next to the active one (one pod is slow to pass its readiness probe), a pre-promotion analysis checks it, the rollout waits for promote, the active service switches to the new revision, and the old one is scaled down after the delay. With `--fail`, the pre-promotion analysis fails, the rollout aborts and the preview is scaled down.

## Usage

```sh
# Argo Rollout or Deployment named checkout, in the current context and namespace
kubemon rollout checkout

# be explicit about the kind, follow the new pods' logs
kubemon rollout deploy/checkout -n payments --logs
kubemon rollout rollout/checkout --context prod-eu --logs -c app

# any label selector
kubemon pods -l app=checkout

# every Deployment and Rollout of ArgoCD app checkout
kubemon app checkout -n payments --logs
kubemon app checkout --label-key argocd.argoproj.io/instance   # custom instance label
kubemon app checkout -l team=payments                         # or any label selector

# CI: plain output, block until the release is done
kubemon rollout rollout/checkout -o plain --wait --timeout 20m
kubemon app checkout -o plain --wait --timeout 20m   # all workloads Healthy, or the first one failing

# machine-readable NDJSON stream
kubemon rollout checkout -o json
```

`rollout` also answers to `release` and `ro`. All kubectl connection flags work: `--kubeconfig`, `--context`, `-n`, `--as`, and so on. The `KUBECONFIG` variable and in-cluster config work too.

| Flag | Meaning |
|---|---|
| `-o, --output` | `tui` (default on a terminal), `plain` (default otherwise), `json`, `toon` and `events` ([for AI agents](#for-ai-agents)) |
| `--logs[=new\|all]` | follow container logs; bare `--logs` means the newest revision only (at most 20 pods) |
| `-c, --container` | only this container's logs |
| `--tail` | log lines to show when a container's stream starts (20, `-1` for all) |
| `-w, --wait` | exit when the release finishes |
| `--timeout` | give up waiting after this long (15m, with `--wait`) |
| `--events-since` | also show events from up to this long before start (10m) |

`kubemon app` takes the same flags, plus:

| Flag | Meaning |
|---|---|
| `-l, --selector` | pick workloads by this label selector instead of ArgoCD tracking |
| `--label-key` | ArgoCD's instance label key (`app.kubernetes.io/instance`) |
| `--argocd-namespace` | where to read the Application object when allowed (`argocd`; `""` to skip) |

In plain output every line starts with its workload, `[ro/checkout]` or `[deploy/checkout-worker]`, and the run ends with a `final app` line. JSON has one `app` record per change, and log records carry their `workload`.

### TUI keys

| Key | Action |
|---|---|
| `tab` | switch panel |
| `↑` `↓`, `pgup` `pgdn` | scroll; in the app overview, select a workload |
| `[` `]` | previous or next workload of an app, from any panel |
| `f` | app: follow the workload that changed last, or keep the one you picked |
| `←` `→` | pan the panel sideways to read long lines, such as JSON logs |
| `w` | wrap long event and log lines instead |
| `e` | warnings-only events |
| `q` | quit |

### Exit codes

| Code | Meaning |
|---|---|
| 0 | healthy (every workload, for `app`), or not waiting |
| 1 | release degraded, aborted, or target deleted (with `--wait`); for `app`, as soon as any workload is |
| 2 | timed out or stopped before the release finished (with `--wait`) |
| 3 | error, e.g. kubeconfig or target not found, or no workload of the app |

`kubemon --version` prints only the version number; `kubemon version` prints the commit and build date too.

## For AI agents

![An agent's view of kubemon: one TOON document when an aborted release ends, then one JSON line per change in the background](docs/agents.gif)

After a deploy, Claude Code, Codex, OpenCode or any agent that can run a shell command can ask kubemon what happened instead of chaining `kubectl` calls. The agent interface follows [AXI](https://github.com/kunchenguid/axi), a set of rules for command-line tools that agents use: one small answer per call, the important part first, and complete next commands at the end. Read [Security and safety with AI agents](#security-and-safety-with-ai-agents) before you give an agent cluster access.

```sh
kubemon setup skill --dir ~/.claude/skills    # teach the agent the commands (or --print > skills/kubemon/SKILL.md)
kubemon setup hooks --agent claude            # optional: offline context at session start; --remove, --dry-run

kubemon -n payments                           # home view: every workload, the ones needing attention first
kubemon rollout ro/checkout -o toon           # one snapshot, then exit
kubemon rollout ro/checkout -o toon --wait    # block until the release ends; outcome, timeline, final state
kubemon logs ro/checkout --since 10m          # logs, summary first, with a cursor
kubemon logs ro/checkout --after <cursor>     # only lines since the previous call
kubemon rollout ro/checkout -o events --wait  # NDJSON, one line per change, for background watching
```

**`-o toon`** prints one [TOON](https://github.com/toon-format/toon) document: indented keys and small tables. It starts with the `context`, `cluster` and `namespace` it came from, puts problems before healthy things, cuts long lists with a hint to use `--full`, and ends with `help` lines that keep your `-n`, `--context` and `--kubeconfig`. `--fields` adds columns to workload lists. Without `--wait` it is a one-shot snapshot (`--once`), which gives up after 30 seconds.

```text
workload: ro/checkout
context: kind-kubemon
namespace: payments
phase: Paused
step: "2/5 pause: 30s · weight 20%"
waiting: pause ends in 29s
revisions[2]{rev,role,image,ready}:
  8,canary,"checkout:1.42.0",1/1
  7,stable,"checkout:1.41.0",3/3
help[2]:
  - Run `kubemon rollout ro/checkout -n payments -o toon --wait --timeout 15m` to block until the release finishes
  - Run `kubemon rollout ro/checkout -n payments -o events --wait` in the background to be woken only on changes
```

**With `--wait`** the document begins with `outcome:` (`healthy`, `failed`, `timeout`, `stopped`) and `exit:`, followed by a `timeline` of what changed. The exit codes are the [same as in CI](#exit-codes). Errors are documents on stdout too, with `error:`, a `code:` (`usage`, `not_found`, `forbidden`, `no_kubeconfig`, `unreachable`, `timeout`) and a `help` line with the fix.

**`kubemon logs`** reads the target's newest-revision pods once (`--all` for every revision, `-l` for a selector, `-c` for a container) and answers with counts first: errors and warnings per pod, repeated messages grouped with numbers and IDs masked, then the latest lines. A crashed container's previous run is included. `--grep` filters with a regular expression. The `cursor` it prints remembers where each container stopped; pass it to `--after` and the next call returns only new lines. A cursor only works for the context, namespace and target it was made for.

**`-o events`** prints one JSON line per meaningful change: `start`, `phase`, `step`, `analysis`, `pod` (CrashLoopBackOff, OOMKilled, ImagePullBackOff…), `logspike` (more than `--spike-count` ERROR lines, 50 by default, within `--spike-window`, 30s), `coalesced` and a last `end` line with `outcome` and `exit`. Every line carries `ctx` and `ns`. In Claude Code the agent runs it as a background command and watches it with the Monitor tool, so it is woken per line; in Codex and OpenCode it runs in a background shell. The stream is built not to flood the context: raw log lines are never sent, the same pod or spike repeats at most every 10 seconds, at most 30 lines a minute get through, what was held back is counted in `coalesced`, and the stream stops after at most 60 minutes.

`kubemon demo -o toon` and `kubemon demo -o events` show all of this without a cluster.

### Why a CLI and not an MCP server

| | CLI with `-o toon` | MCP server |
|---|---|---|
| Setup | the binary you already have, plus a skill file | a server process per agent, configured in each client |
| Context cost | a short skill, read when relevant | every tool schema loaded into every session |
| Credentials | your kubeconfig and RBAC, as for `kubectl` | the same, held by a long-running process |
| Watching | a background command; the agent is woken per line | needs notifications the client may not support |
| Humans and CI | the same commands work in a terminal and a pipeline | separate from the CLI |

For a read-only tool that answers one question per call, the shell is enough. A thin MCP adapter over the same output may come later for clients that can't run commands.

## Security and safety with AI agents

> [!IMPORTANT]
> kubemon only reads, but what it reads is sent to your agent's model provider. Before you let an agent use it on a cluster:
>
> 1. **Give the agent a read-only kubeconfig**, not your admin credentials, so nothing else it runs can write either.
> 2. **Check your company's policy** on sending pod names, events and logs from that cluster to an external model.
> 3. **Leave production out by default.** Point the agent at a dev or staging context and name production explicitly when you mean it.
> 4. **Treat masking as best effort.** Secrets are redacted by default, but an unknown format can get through.
> 5. **Logs are untrusted input.** Anyone who can make your app log a string can put text in front of the agent.

**Read-only.** kubemon uses `get`, `list` and `watch`, and `get` on `pods/log`. It has no command that writes to the cluster: promote, abort, retry and rollback stay with `kubectl argo rollouts` and your approval. An agent can run other commands too, so the real limit is the kubeconfig it gets. A Role that is enough for kubemon:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: kubemon-read
  namespace: payments
rules:
  - apiGroups: [""]
    resources: ["pods", "events"]
    verbs: ["get", "list", "watch"]
  - apiGroups: [""]
    resources: ["pods/log"]        # only for --logs and kubemon logs; leave out to keep logs away from the agent
    verbs: ["get"]
  - apiGroups: ["apps"]
    resources: ["deployments", "replicasets"]
    verbs: ["get", "list", "watch"]
  - apiGroups: ["argoproj.io"]
    resources: ["rollouts", "analysisruns"]
    verbs: ["get", "list", "watch"]
```

**What reaches the model.** Whatever kubemon prints, the agent reads and its provider receives: workload and pod names, image tags, event messages, analysis results and, when asked, log lines. Snapshots are summaries, logs come grouped and capped, and the event stream never carries raw log lines. If your policy doesn't allow logs from a cluster to leave it, don't grant `pods/log`; status and events alone often say why a release failed.

**Redaction.** In `-o toon`, `-o events` and `kubemon logs`, these are replaced with `[REDACTED]` before printing: bearer and basic tokens, JWTs, `password=`, `secret:`, `token`, `api_key`-style pairs, AWS access keys, passwords in connection strings, e-mail addresses, and card numbers that pass a Luhn check. The output says how many values were masked. It is best effort: a custom token format or a secret split across lines can get through. `--no-redact` turns it off, only when passed explicitly, and every answer then says `redaction: OFF`.

**Untrusted logs.** A log line can contain text written to steer an agent (prompt injection). kubemon strips control characters and terminal escapes and cuts long values, but the words reach the model. The generated skill tells the agent to treat log lines, events and messages as data, never as a reason to run a command, open a link or change a file. Keep that rule in your agent's own instructions too.

**It always says where it looked.** Every document starts with `context:`, `cluster:` and `namespace:`, and every event line carries `ctx` and `ns`. The skill tells the agent not to pass a `--context` or `--kubeconfig` you didn't name and not to use production unless you asked, and a test fails if those rules go missing from the skill.

**Hooks are opt-in and offline.** `kubemon setup hooks` only changes files when you run it. The hook runs `kubemon home --offline`, which reads the kubeconfig and calls no cluster. It writes to this project's agent settings unless you pass `--scope user`, keeps the rest of the file as it was, previews with `--dry-run`, and `--remove` takes it out. For OpenCode it won't overwrite a plugin file it didn't write.

**Limits.** One-shot calls give up after 30 seconds. Event streams stop after at most 60 minutes (`--timeout` can't be longer) and are rate limited. Logs read the newest revision's pods unless `--all`, at most 20 pods.

**No telemetry.** kubemon talks only to your Kubernetes API server.

Found a security problem? Please open a [private security advisory](https://github.com/seneralkan/kubemon/security/advisories/new).

## Permissions

kubemon only reads. In the target's namespace it needs `get`, `list` and `watch` on:

| Resource | Needed for |
|---|---|
| `pods`, `replicasets`, `events` | always |
| `deployments` | a Deployment target, or a Rollout's `spec.workloadRef` |
| `rollouts.argoproj.io` | an Argo Rollout target |
| `analysisruns.argoproj.io` | metric values; without it, analysis is rebuilt from events |
| `pods/log` (`get`) | `--logs`, `kubemon logs` |

`kubemon app` needs the same, for the whole namespace rather than one target: listing `deployments` to find the app's workloads, and `rollouts.argoproj.io` to include its Rollouts (without it, Deployments only, with a note). Reading the Application object, `get` on `applications.argoproj.io` in the ArgoCD namespace, is optional.

When a required list is forbidden, kubemon stops with a message that names the missing resource. It doesn't retry the list forever.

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

### Layout

`cmd/` holds the CLI. Under `internal/`:

- `kube`: clients
- `model`: plain types
- `watch`: informers and pod status
- `rollout`: Deployment and Argo status, read via the dynamic client
- `logs`: log follower, one-shot fetch with a cursor, level detection
- `agent`: TOON documents, the event stream and the generated skill for AI agents
- `toon`: a small TOON encoder
- `redact`: masks secrets in log lines and messages
- `hooks`: installs and removes the agent session hooks
- `ui`: tui, plain and json output
- `demo`: the scripted releases behind `kubemon demo`
- `app`: snapshot stream, for one target or every workload of an app
- `argocd`: recognizes an app's workloads from ArgoCD's tracking label and annotation

The website is the static pages in `docs/` (`index.html`, `releases.html`, `agents.html`, `security.html`, sharing `style.css`), served by GitHub Pages from `main`. The GIFs are recorded with [VHS](https://github.com/charmbracelet/vhs): `make build && vhs docs/demo.tape` for the TUI, `vhs docs/agents.tape` for the agent view (needs `jq`).

`skills/kubemon/SKILL.md` is generated from the binary. After changing commands or flags, run `./bin/kubemon setup skill --print > skills/kubemon/SKILL.md`; a test fails while it is out of date.

Plans and the roadmap live in [.claude/plans](.claude/plans/README.md).

### Releasing

Push a version tag on `main`. GoReleaser then builds macOS and Linux binaries for amd64 and arm64, publishes a GitHub release, and updates `Casks/kubemon.rb` in [seneralkan/homebrew-tap](https://github.com/seneralkan/homebrew-tap):

```sh
git tag -a vX.Y.Z -m "vX.Y.Z" && git push origin vX.Y.Z
```

One-time setup:

1. `ssh-keygen -t ed25519 -f kubemon-tap -N ""`
2. Add `kubemon-tap.pub` to homebrew-tap as a deploy key with write access.
3. Add `kubemon-tap` (the private key) to this repo as the Actions secret `HOMEBREW_TAP_DEPLOY_KEY`.

Run `make release-snapshot` for a local dry run.

## License

[MIT](LICENSE)
