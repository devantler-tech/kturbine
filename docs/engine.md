# Running a configured engine

For an offline first run, start with the [local examples](../README.md).
The commands here are for operators with a working kagent setup. The files
in `testdata` are catalogs and rules for a shortlist. Engine settings are
a different JSON object.

## What you need

- A repository with a reviewed check plan. This version includes
  `devantler-tech/provider-healthchecks` and `devantler-tech/provider-umami`.
  Adding another repository requires a reviewed plan in the program.
- One kagent agent per lane. Each lane fixes a model, reasoning level and
  way of paying. The harness must report the model and effort.
- A private, persistent state directory for one engine, an existing parent
  directory for the stop file, GitHub access and the claim and text scripts.
- A Docker runner or cluster set up to isolate the checks. See
  [checks in a cluster](#checks-in-a-cluster).

Use the reviewed settings for your installation. Keep them out of source control.
Paths below are absolute where specified. The table names JSON fields, with
dots indicating nesting.

| Field                                            | What to provide                                                                                                                 |
|--------------------------------------------------|---------------------------------------------------------------------------------------------------------------------------------|
| `state`, `stop`                                  | Absolute paths. Choose a new state directory for the first setup. The stop file prevents new work while present.                |
| `kagent.url`                                     | The agent service endpoint                                                                                                      |
| `github.api`, `github.clone`, `github.tokenFile` | GraphQL endpoint, repository URL prefix and absolute path to the operator-managed token file                                    |
| `scripts.claim`, `scripts.text`                  | Absolute paths to `agent-claim.sh` and `pr-body-contract.sh`                                                                    |
| `checks`                                         | `memory`, `cpus` as strings and either `docker` (the executable) or `cluster`                                                   |
| `maxLines`, `maxFiles`, `sessionMinutes`         | Positive limits for a patch and one agent attempt                                                                               |
| `lanes`                                          | Map each lane name to its `agent` in namespace/name form, `runsPerDay` and `runsPerTask`                                        |
| `workflows`                                      | Map each task type to its named options. See [choosing](#choosing-an-option).                                                   |
| `listPrices`                                     | Public token weights by model for comparisons on a plan. Include input, cached and output, plus written when billed separately. |

## Commands

From the repository root, build as in the README. Replace the filenames
with your own. Choose **one action** per invocation. These are alternatives,
not a sequence. The first four examples cover setup, recovery and reporting.

```bash
./kturbine -config settings.json -create
./kturbine -config settings.json -add-lane new-lane
./kturbine -config settings.json
./kturbine -config settings.json -report
```

- Use `-create` once. Setup prepares empty ledgers next to the target, then
  renames the complete directory. Reserve the sibling `.NAME.kturbine-setup`
  for a state directory called `NAME`. After a stop, retry setup if the target
  is absent. Never delete existing state to clear an error.
- Only use `-add-lane` for a new lane already added to the settings.
- The report reads existing run records. A fresh setup has none until the
  engine has opened them. Check the directory before assuming records are missing.

## Recover after a stop

Run `./kturbine -config settings.json` with the same state and agent identity.
It ends old sessions and checks, looks for a draft and records the result
before taking new work. With no confirmed draft, a crashed run counts as
lost with its ledger cost. Fix any reported storage or service error and
retry cleanup. Leave the state directory and its notes intact.

Sending `-task` again requests another attempt. The engine names the existing
draft and stops if it is waiting for review or was kept. A closed or repaired
draft allows follow-up work.

**Before upgrading**, update all readers of the private records. Before a live
publication, the engine saves the checked attempts in a `progress` line.
The previous version refuses the file at that line, even after the run ends.
To recover, use a version that reads checkpoints with the original state.
Never delete the line, replace a ledger or run setup again to force a downgrade.

## Tasks and drafts

**Both task commands start real work.** Even without `-draft` the agent can
use a run, take a GitHub claim and incur charges. The engine shows the patch
and records the run as held. With `-draft` it can open a pull request.

```bash
./kturbine -config settings.json -task task.json
./kturbine -config settings.json -task task.json -draft
```

If GitHub leaves out part of the issue history or branch list, the engine
holds the task. After a lost reply it checks the original branch for a
draft. It checks again before treating a pending write as absent. If the
draft appears even later, inspect the issue on GitHub before retrying.

A task file needs the issue ID, a configured type and a self-contained prompt.
The agent gets the issue number and your prompt. Include the relevant facts
from the issue. This example only illustrates the format.

```json
{"id":"owner/repository#7","type":"fix","difficulty":"small","prompt":"Return an empty list when there are no matches."}
```

Supply `small`, `large` or `sensitive` as [defined in the design](design.md#which-option-does-a-task-get).
Omitting difficulty selects `sensitive`. Setting `urgent` to true avoids the
Priority lookup. Otherwise a failed lookup counts as normal priority.

## Choosing an option

Each option has a name and one or two steps. The second runs if the first
fails its checks. A step names a configured lane, its model and its effort.
For example, the following object is the value of `workflows` in the settings.

```json
{
  "fix": {
    "options": [
      {"name": "single", "steps": [{"lane":"plan","model":"model-a","effort":"high"}]}
    ]
  }
}
```

With several options set `accepted` to the required share. The option with
the fewest finished tasks takes the next turn. Held and lost runs do not
count, so an option that cannot run may keep its turn until repaired.
A different lane, model or effort starts a new history.

For tasks with reviewed `proven` options by difficulty, list today's choice
first. The engine uses the latest 30 finished tasks for each. Sensitive tasks
favor acceptance, urgent tasks favor completion time, and normal tasks favor
cost per accepted result. With spare capacity a normal task can favor
accepted results per hour. A failed attempt can move the task up a difficulty level.
[The design](design.md#which-option-does-a-task-get) explains the rules.

## Check outcomes

```bash
./kturbine -config settings.json -judge
./kturbine -config settings.json -judge-preview
./kturbine judge-sample -records records -batch 1
```

`-judge` looks up every draft that is due and records it as kept, repaired or closed. Run it once a day. It only reads from GitHub.
The first look is 7 days after the draft was merged or closed, the second 30 days after it was merged. A draft that is open or not
due gets no verdict. A merged draft needs complete histories for both the issue and the draft. If a read fails or either
history is incomplete, the command leaves that verdict pending, reports the error and asks again on the next run.

A draft counts as repaired if its issue was opened again, or if a merged pull request in the same repository names the draft or
its issue and its title starts with `fix` or `revert`. A repair that names neither is not seen. While the engine works, the
records are locked and the command fails.

`-judge-preview` compares the current rule with the candidate on the same due drafts. The candidate also counts a new Bug in
the same repository if its description names the pull request within the review window. The preview reads the ledger and
GitHub and prints the two rule versions and their verdicts. It writes no verdicts. Its output belongs in the private store.

`judge-sample` prepares a second look from 30 first draft verdicts at a time in the order they were recorded.
Batch numbers start at 1. Each complete batch samples up to ten kept drafts and ten repaired or closed drafts,
then mixes them. The JSON array gives the reviewer only pull request references. Run it on a copy in the private
store and check the references can be shared with the reviewer. Asking another provider and recording its
independent review are separate steps. The command only reads the records file and repeats the same selection
for a batch even after more verdicts are recorded.

## Read the report

`-report` groups tasks by type, difficulty and option. It never changes settings.
**Finished** includes failed checks and drafts with verdicts. **Accepted**
counts kept drafts. Waiting drafts have no verdict yet. A later repair
can change what counts as kept.

Cost per accepted result includes failed attempts on finished tasks.
The report keeps paid charges separate from usage on a subscription.
Public token rates supply a comparison weight for subscriptions. They do
not tell you the subscription bill. Missing usage takes the highest known
weight for that option. Without evidence for the model and effort, the report
withholds a cost recommendation.

The time column shows when nine out of ten finished tasks had a usable draft,
including retries and checks. A dash means that time could not be established.
The report waits for enough finished tasks for each option before suggesting
a change. Only the latest 30 count for proven options.

## Repeat a comparison

Only run repeats with reviewed closed lanes and the pre-registered settings.
The first command starts work. The second only reads results. The list
and [comparison rules](design.md#comparing-options) are fixed before the run.

```bash
./kturbine -config settings.json -repeat tasks/fix.json
./kturbine -config settings.json -report -repeat tasks/fix.json
```

The [registered list](../tasks/fix.json) contains the prompts, base commits,
held-back tests and exceptions. Repeating the command resumes from the records.
Repeated work stays separate from live work and takes no claim or draft.
A question mark in the cheaper count means the prices were incomplete.

Use the configured `repeat.listen` and `repeat.url` and at least two
`repeat.options` for the type, with the current choice first. Each option
needs one step on a closed subscription lane with the registered retry
allowance. The agent needs Git, curl, tar and the Go version of the check
image. Limit the agent to its model and the engine’s file server, as in the
[network rules](../network/rules.yaml). Disable provider-side search and
page retrieval too. Never share the solution or later repository history.

## The model and its level have to be the right ones

The harness has to say which model answered, in a line such as `[lane] this turn was served by <model>`. Without it, or with
another model, the session is ended and the task held. The same goes for the reasoning level, with the line
`[lane] this turn ran at <level> effort`. If the harness writes no such lines, an agent could write them
itself. So only use a lane whose harness is known to write both.

For Claude the level is the one that was asked for, because the provider's answer names none. It does not prove how hard the model
thought. If the harness can't tell the level, it writes `unknown`, and the task is held.

A third line says what the session used, with the reasoning as part of the output:
`[lane] this turn used <n> input, <n> cached, <n> written, <n> output tokens`. It goes into the records. Without it the
task goes on, and the attempt counts as unmeasured.

Claude Code's line does not cover sub-agents, so a lane with a Claude model only starts with `"subAgents": "off"` in its
settings. The agent is then told to work alone, and the session ends at its first call of the tools Agent, Task, Skill or Workflow.
The sub-agent may already have worked for a few seconds. A `claude` the agent starts in its own shell is not seen.

The client's notes directory has to outlive the process. `Recover` has to run for every lane at the start, then `claim.FreeAll`. A lane
whose note stays has a session that kagent did not end: look at that session before removing the note.

## Paid lanes

A lane with `paid` in the settings costs money per call, and needs `meter` there too: where the meter listens, and the most a month,
a day and a task may cost. The meter runs inside the engine and shares its ledger, so spend that was counted stays counted over a restart. A call
that was running when the engine died counts at the most it could have cost. A paid lane still has its runs a day and tries for one task.

- The agent finds its model at `http://<engine>/lanes/<lane>`. It has no credential for the provider.
- `paid.upstream` is an address that adds the credential and passes the call on. Only the engine may reach it.
- **Network rules have to close every other way from the agent to a model.** The [network rules](../network/rules.yaml) show which ones, and a test
  proves that they work there. The engine can't see a way that is left open. It only notices an agent that never used the meter at all,
  and then holds the task.
- The connection to the meter isn't encrypted, so it belongs inside the cluster.

## Checks in a cluster

With `checks.cluster` in the settings, a check is two Pods in a namespace of its own. The first downloads dependencies. The
second runs the checks and may reach only the engine's file server, where every address works once. The namespace needs:

- a network rule for Pods with the label `kturbine/step: fetch`: names, the module proxy and the engine's file server;
- a network rule for Pods with the label `kturbine/step: check`: the engine's file server only, and no names
  (DNS). Before the checks start, the Pod tries the Kubernetes API, two addresses on the
  internet and a name. If one answers within two seconds, nothing runs. It does not notice an open address that only your network has,
  or a resolver that does not know that name. The first rule is not tested;
- a role for the engine there: create, get, list, delete and deletecollection on `pods`, get on `pods/log`;
- a limit on processes per Pod (`podPidsLimit`) on its nodes. A Pod cannot set one itself;
- a quota, which also covers a second engine by mistake. `atOnce` bounds one engine.

The engine's Pod needs its address in `POD_IP`, and a volume of its own for `checks.cluster.dir`,
which two engines may not share.
The image of a plan needs `sh`, `tar`, `curl`, `find` and `chmod`.

GNU tar keeps a 0500 cache directory read-only, while BusyBox transfers and
repeat archives add owner write access (0700) so children can be restored,
without changing file modes.

If a worker dies or its result is incomplete, check its exit status, storage and
logs before retrying. Restart the engine to finish removing old workers.

## Compare chat models

From the repository root, use the [local build](../README.md#try-it-locally)
to compare two fictional chat reports.

```bash
./kturbine chat-value testdata/chat-value/policy.json \
  testdata/chat-value/model-a.json testdata/chat-value/model-b.json
```

Look for `"winner":"model-a"`. Model A answers all 20 cases correctly.
Model B is faster and answers 19 correctly, but its `criticalMisses` is 1
and its `eligible` is false. The figures illustrate the comparison with
made-up measurements. The command runs offline.

To compare your own trials, replace the three files with your policy and
one report per model. A single report checks whether one model qualifies.
Use a fixed set of fictional questions, keep the answer key outside the
agent, and verify the serving model and measurements at collection.

The policy has a versioned `suite` name, `cases` mapping 20 to 10000 unique
case IDs to expected topics, `critical` listing topics that must always be
right (use `[]` when there are none), `minCorrect`, `maxP95Millis` and
`models` mapping each allowed model to four positive integer weights. Use
common units for input, cached input, cache writes and output across models.
Weights express relative usage. They do not measure a bill.

Each report gives the same `suite`, one `model` and a `results` array
with each case once. Each result includes `id`, observed `topic`, positive
elapsed `millis` and four `tokens` counts in the same order. Include all
attempts in usage and the full wait in the time. Never include messages.
Change the suite name when the questions or prompts change.

The command returns JSON with the winning model and ranked scores. Check
the exit status first. Missing evidence, an unknown model, repeated reports
or no qualifying model stop the comparison. When no model qualifies, the
error gives each model's numbers. Discard partial output on error.
Use the result in a reviewed settings change. See [the ranking](design.md#value-depends-on-the-work).
