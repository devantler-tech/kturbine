# AGENTS.md

## What this is

KTurbine runs a coding task on kagent: a cheaper model tries first, the repository's own checks judge the result, and a
stronger model works once if they fail. [Contributing](docs/testing.md) describes the parts, [the engine page](docs/engine.md)
how to use them, and [the design](docs/design.md) why they are built this way. Read all three before you change anything.

The offline `chat-value` command compares measured replies against a separate chat policy. It never submits a task.

The open work is in the epic [#14](https://github.com/devantler-tech/kturbine/issues/14), in its order.

## Validate

```bash
gofmt -l . && go vet ./... && go test -race ./...
golangci-lint run
shellcheck image/*.sh kagent/*.sh network/*.sh
```

These need no network, account or key. `network/test.sh` needs Docker and KSail and starts a cluster. It runs on every pull
request, so leave it to CI if you have neither. The linters in CI also check spelling: add a new technical word to
`.cspell.json`.

## Rules

- **The repository is public.** No keys, prices we pay, budgets, customers, server names or weaknesses, in the code, a test, an
  issue or a pull request. Recorded requests in `meter/testdata` have their texts taken out.
- **It is public source code, not open source.** See [LICENSE](LICENSE), PolyForm Shield 1.0.0.
- **When in doubt, stop.** A missing price, ledger, stop switch or model line ends the work or holds the task. Never replace such
  a stop with a guess or a default.
- **A paid agent has only the meter.** Change `network/rules.yaml` and its test together.
- **A session, a claim and a check Pod never stay behind.** `killed_test.go` kills the engine to show it. A new thing that outlives
  the process needs the same clean-up at the next start, and a test.
- **Simplest first.** Add a part, a setting or a dependency only for a gain you can name.
- **Only the maintainer** creates or enters a key, buys something, raises a budget, or allows private code to go to a new provider.

## Maintenance

- Take the next open issue of the epic that nothing blocks. A step that only the maintainer can do is named on its issue.
- Before every kagent update, run `kagent/against-kagent.sh` against the new version.
- When Claude Code or Codex changes what it sends, the meter refuses it. Record the new shape in `meter/testdata` first, then teach
  the meter.
- Keep this file, the README and the design true to the code in the same pull request.
