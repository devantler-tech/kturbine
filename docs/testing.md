# Contributor checks

Run from the root of the source tree on Linux with Go 1.27.5, a C compiler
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

| Variable | Prerequisite |
|---|---|
| `CLAIM_SCRIPT` | Absolute path to the real claim script, its tools and a Git identity set up for signed fixture commits |
| `TEXT_SCRIPT` | Absolute path to the real PR body contract script and its tools |
| `GO_IMAGE` | Docker and a Go Alpine image pinned by digest. The fetch container needs the module proxy. |
| `KAGENT_CHECKOUT` | Disposable checkout of the matching kagent version including its Go module |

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
