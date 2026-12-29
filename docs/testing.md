# Contributing

## The parts

[The design](design.md) explains the choices behind them.

- `budget`: the ledger. A call is reserved at the most it can cost and settled at what it did cost.
  Make it once with `Create`. If it ever refuses to open, find out why before starting a new one, and
  carry the month's spend over as its first entry.
  `Runs` limits a subscription lane by runs a day and tries for one task.
- `meter`: the proxy a paid agent's model calls pass through. It forwards only what it knows.
  `testdata` holds the shape of what Claude Code 2.1.355 and Codex 0.180.0 send, with the texts taken out.
- `claim`: takes a task with
  [`agent-claim.sh`](https://github.com/devantler-tech/monorepo/blob/main/.claude/scripts/agent-claim.sh), renews it, and ends the work
  if it is lost. A task's ID is `owner/repository#number`. Its directory belongs to one engine and has to outlive the process.
  GitHub App tokens last an hour, so `Script` asks for one before every call.
- `cascade`: the workflow itself.
- `kagent`: runs a step as a kagent session, and checks which model answered and at which reasoning level.
- `work`: turns an agent's answer into a Git tree. Nothing of it is checked out on the engine's computer. It refuses changes
  that are too large, that are no plain files or no pure `git diff` output, or that touch what agents and checks do (`.github`, `AGENTS.md`).
- `checks`: runs the repository's own checks on that tree in a container without network, rights or credentials, with Docker or in the
  engine's own cluster. If they also fail without the change, or run out of memory or disk, nobody has judged it, and the
  task is held. With Docker everything a check writes counts as memory, so a large repository needs the cluster.
- `draft`: commits exactly the checked tree through GitHub's API, reads it back, and opens a draft pull request.
- `records`: every run's start and end with its models, levels and tokens, and later what became of its draft. They also say whose
  turn it is.
- `compare`: says which option tries a merged change next, and what the tries show.
- `notes`: keeps an agent's notes in a WebDAV store and puts them aside when a run is cut off. A run can save a copy while it
  works. A run can also take a private snapshot, release the lease while it works and reconcile its edits with intervening saves
  when it finishes. `RunSnapshot` runs this sequence in a private scratch directory supplied by the harness. The harness owns
  cleanup and restart recovery, and keeps the scratch copy when the store cannot confirm recovery. The package comes from
  the Platform repository.
- `pace`: reads what a subscription's provider says about its limits, and decides whether a run may work now or leaves the rest of the
  week to later runs. It comes from the Platform repository too, and nothing here uses it yet.
- `runlog`: saves what a run did: its transcripts without secrets and private notes, a report, and a short row for comparisons. It
  removes the oldest records when they take too much space. It comes from the Platform repository too, and nothing here uses it yet.
- `sendback`: sends an agent back to work when it ends its turn while there is still something it can start, a fixed number of times. It
  comes from the Platform repository too, and nothing here uses it yet.
- `main.go`: the program that joins the parts, and runs the meter when a lane costs money per call.
- `network`: shows in a throwaway cluster that a paid agent reaches its model through the meter only, and that an agent that repeats
  merged changes can't look the answer up. `rules.yaml` has the network rules both need.
- `trial`: the whole engine with scripted providers and `go test` as the checks. It costs nothing.

## Checks

Run from the root of the source tree on Linux or macOS with Go 1.27.5, a C compiler
for the race detector, Git and a POSIX shell. The default tests use local
fixtures. They need no agent account or external model.

```bash
gofmt -l .
go vet ./...
go test -race -count=1 ./...
```

Formatting should print no paths. The optional checks below require extra
tools or repositories. Supply the shell variables first. Run the relevant
line only. They are unnecessary for the README examples.

| Variable          | Prerequisite                                                                                           |
|-------------------|--------------------------------------------------------------------------------------------------------|
| `CLAIM_SCRIPT`    | Absolute path to the real claim script, its tools and a Git identity set up for signed fixture commits |
| `TEXT_SCRIPT`     | Absolute path to the real PR body contract script and its tools                                        |
| `GO_IMAGE`        | Docker and a Go Alpine image pinned by digest. The fetch container needs the module proxy.             |
| `KAGENT_CHECKOUT` | Disposable checkout of the matching kagent version including its Go module                             |

```bash
AGENT_CLAIM="$CLAIM_SCRIPT" go test ./claim
PR_BODY_CONTRACT="$TEXT_SCRIPT" go test ./draft
CHECK_IMAGE="$GO_IMAGE" go test ./checks
bash kagent/against-kagent.sh "$KAGENT_CHECKOUT"
```

The last check uses kagent’s own test endpoint. Run it before a kagent update.
The following slow checks also need Docker and network access to public
repositories. They check the reviewed plans and the registered task list.

```bash
LIVE_CHECKS=1 go test -timeout 80m -run Reviewed ./checks
TASK_LIST="$PWD/tasks/fix.json" go test -timeout 0 -run List ./checks
```

## Check a downgrade

Build the preceding revision with `go build -o /tmp/kturbine-previous .`
before applying the records change. In the new tree run

```bash
KTURBINE_PREVIOUS=/tmp/kturbine-previous go test -race -count=1 -v -run '^TestCheckpointDowngrade$' .
```

The previous reader and writer should refuse the checkpoint without
changing any ledger, even if a later line was cut short.

## Interrupt and restart runs

The default suite cuts each side of the effects in four run paths and
samples 128 random sequences. To run 10,000 sequences per seed and print
the inputs for replay, run

```bash
for seed in 940082 20261229; do
  KTURBINE_SEED=$seed go test -race -v -count=1 -run '^TestRecoverySequences$' . || exit 1
done
```

A failure names the seed and sequence. Repeat that seed to replay it.
The tests reopen real ledgers with temporary state and local stand-ins.
When changing the run path, add a fault test and update the matching row
in `recovery_table_test.go`. The coverage check compares call lists and
test names. Reviewers still need to check what each test proves.
