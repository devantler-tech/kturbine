# KTurbine

If you use one coding agent, how do you know when to try a different model?
KTurbine can show you what changed in a model catalog. With a configured
[kagent](https://kagent.dev) setup, it can also run a task, check the patch
against your repository’s tests and track whether the merged change lasted.

Passing tests gets a change to review. A merged change counts as accepted if
it survives the first seven days without a detected repair or revert. KTurbine
checks again after thirty days. You can compare the cost of the work you kept,
including failed attempts, before changing your agent’s settings.

For short chat replies, [compare recorded trials](docs/engine.md#compare-chat-models)
with `kturbine chat-value`. Use an answer key and response times to choose
a model for chat independently of the coding engine.

## Try it locally

Suppose your agent needs to call tools to edit files. Did the catalog stop
listing tool support for its model?

Use **Linux or macOS, Go 1.27.5 and a shell**. From the root of this source tree, run
these two commands. They need no account, agent, cluster or network connection.

```bash
go build -o kturbine .
./kturbine market-changes testdata/before.json testdata/after.json
```

With Docker on Linux x86-64, you can run the same comparison from a release
image. Run this from the source tree root. Docker pulls the image if needed.
The comparison runs without network access and mounts the sample files
read-only.

```bash
docker run --rm --network none --read-only --cap-drop ALL --security-opt no-new-privileges \
  --mount "type=bind,source=$PWD/testdata,target=/examples,readonly" \
  ghcr.io/devantler-tech/kturbine:2.31.1 \
  market-changes /examples/before.json /examples/after.json
```

Look for `"changes":["toolCalling"]`. In these fictional files the value for
`example/coder` went from `true` to `false`. Check the provider’s documentation
before relying on that model to use tools. An empty array (`[]`) means
KTurbine found no changes. The command leaves both files alone.

**Use your own data.** [Compare two saved catalogs](docs/catalogs.md) from
the same source or make a shortlist for the model you use today.
Run `./kturbine -h` to see the available commands.

## Try a chat comparison

With the same local build, [compare two sample chat reports](docs/engine.md#compare-chat-models).
The example shows why a faster reply can miss the requirements for a chat task.

## See a task go through the checks

With Git installed, run the local exercise from the same directory.

```bash
go test -count=1 -run '^TestTheWholeChain$' -v ./trial
```

Look for `PASS: TestTheWholeChain`. A scripted first answer has no patch.
The second supplies one. The test checks the resulting Git tree, records a
simulated draft and releases the task. All services are fakes. Nothing is published.

## Where it is going

A choice before each task, a harness inside each agent’s run, and a scoreboard
outside the runs: each task gets the provider, the model, the reasoning level
and the way of paying that are proven for it.
[The direction](docs/design.md#direction) says why, and
[the plan](https://github.com/devantler-tech/kturbine/issues/14) has the steps.

It is early. The parts are tested, but KTurbine has not opened a real pull
request yet. It is written for one organisation’s repositories, scripts and
agents, and other set-ups need changes in the code.

## Before running a real task

KTurbine does not attach to an agent already running on your machine.
Real tasks need reviewed settings, a supported repository, kagent and a
place to run isolated checks. **A task can start an agent and use a run
even without `-draft`.** There is no need to set this up for either example.

- [Engine commands and settings](docs/engine.md) cover tasks and reports.
- [Recover after a stop](docs/engine.md#recover-after-a-stop) before sending a task again.
- [Design](docs/design.md) explains how KTurbine chooses an option, checks each run
  and compares outcomes.
- [Contributing](docs/testing.md) lists the parts of the program and the tests.

## Image

`image/build.sh <name>` builds the image and runs its checks without network access or elevated privileges.
The image holds the engine, Git, the GitHub command line, and
the claim and text scripts at one reviewed commit in `/scripts`, with their own terms.

Nobody sets a version by hand. When a merged title starts with `feat:` or `fix:`, `release.yaml` makes the next version.
Its tag, such as `v1.0.0`, starts `cd.yaml`, which builds, pushes and signs `ghcr.io/devantler-tech/kturbine:1.0.0` and checks the
signature. A published image stays public.

## License

KTurbine is public source code under the [PolyForm Shield License 1.0.0](LICENSE).
You may use, change and share it, including at work. The license excludes
providing a competing product. See the license for the full terms.
