# KTurbine

KTurbine is to get the most proven work out of every coding agent on [kagent](https://kagent.dev): each task gets the provider, the
model, the reasoning level and the way of paying that are proven for it. Proven means that the results were accepted.

**Where it is going:** a choice before each task, a harness inside each agent's run, and a scoreboard outside the runs.
[The direction](docs/design.md#direction) says why, and [the plan](https://github.com/devantler-tech/kturbine/issues/14) has the steps.

**What it does today:** it is a program beside the agents. It gives a task to a kagent agent, runs the repository's own checks on the
answer, and records which model and level gave an accepted result, and at what cost. A cheaper model can work first, and a stronger
one once if the checks fail. Paid model calls stop before they cross a budget.

It is early: the parts are tested, but it has not opened a real pull request yet. It is written for one organisation's
repositories, scripts and agents, and other set-ups need changes in the code.

## How it is built

[The design](docs/design.md) explains the choices. The parts are:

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
- `kagent`: runs a step as a kagent session, and checks which model answered and at which reasoning level. See below.
- `work`: turns an agent's answer into a Git tree. Nothing of it is checked out on the engine's computer. It refuses changes
  that are too large, that are no plain files or no pure `git diff` output, or that touch what agents and checks do (`.github`, `AGENTS.md`).
- `checks`: runs the repository's own checks on that tree in a container without network, rights or credentials, with Docker or in the
  engine's own cluster. See below. If they also fail without the change, or run out of memory or disk, nobody has judged it, and the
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

## Use

```bash
kturbine -config <settings> -create            # once: makes the state directory
kturbine -config <settings> -add-lane <lane>   # once for a lane that is added later
kturbine -config <settings>                    # only finishes what the last start left
kturbine -config <settings> -task <task>       # one task; shows the finished change
kturbine -config <settings> -task <task> -draft   # and opens the draft
kturbine -config <settings> -judge             # records what became of the drafts
kturbine -config <settings> -judge-preview     # compares verdicts on due drafts without saving them
kturbine judge-sample -records <records> -batch 1 > review-sample.json
kturbine -config <settings> -report            # prints what an accepted result costs with each option
kturbine -config <settings> -repeat <list>     # tries merged changes again with every option
kturbine -config <settings> -report -repeat <list>   # prints what those tries show
kturbine market-import models.dev snapshot.json > after.json
kturbine market-import openrouter snapshot.json > after.json
kturbine market-changes before.json after.json     # compares two saved public model catalogs
kturbine market-candidates rules.json after.json   # picks what is worth a test, by reviewed rules
kturbine market-update rules.json last.json        # reads models.dev, then does all of the above
```

The market report reads two JSON arrays of model entries. Each entry has a `provider` and `model`.
Optional fields include `prices` (public US dollars per million tokens, keyed by `input`, `cached`, `written`
or `output`), `longPrices` (the prices of a request larger than `aboveTokens`), `reasoningLevels` (an array of names), `releasedOn` (a day or a month), and `retireOn` (a date such as `2027-01-31`).
The importers also record advertised `toolCalling`, `reasoning`, and `contextTokens` when the source provides them.
Models.dev entries can also supply a `canonicalModelId` for the underlying model across sellers.
An omitted field stays unknown. An explicit false capability or zero price keeps its published meaning.
The report lists new entries, observed field changes and entries missing from the newer file. A missing
entry calls for a source check. A provider's stated retirement date is a separate field.
The command reads both files before reporting and leaves engine settings and the saved catalogs untouched.

`market-import` writes that array to standard output. A saved [models.dev v1 catalog](https://github.com/anomalyco/models.dev#api-reference)
supplies published text token prices, named reasoning effort levels, capability flags and context limits. Supply a complete, unfiltered
snapshot for each day, and import both snapshots from the same source before comparing them.

A saved [OpenRouter model list](https://openrouter.ai/docs/guides/overview/models) supplies base text
token prices, listed deprecation dates and context limits. Its supported parameter list supplies the capability claims.
The importer keeps OpenRouter's full model IDs under the
`openrouter` provider, so its prices and variants stay separate from the model maker's own rates.
Dynamic prices and unnamed reasoning levels stay unknown. Prices for other units and conditional
price overrides are outside the comparison.

`market-candidates` sorts one catalog into three groups: `test` for a provider whose plan we have, `recommend` for one that
needs a key or a purchase, and `rejected` with the reasons. It also warns when a model in use ends, is missing, has no price, or no longer has a level you use it at.
It reads no network and starts nothing. The rules are a reviewed file:

```json
{
  "inUse": [{"provider": "example", "model": "today", "levels": ["medium"]}],
  "avoid": [{"provider": "never"}, {"provider": "example", "model": "refused"}],
  "plans": ["example"],
  "planModelLines": [{"provider": "example", "models": ["work-1", "work-2"]}],
  "reviewed": ["other"],
  "contextTokens": 200000,
  "tokens": {"input": 20000, "cached": 900000, "written": 60000, "output": 15000},
  "paidAsInput": {"other": ["written"]},
  "saving": 0.2
}
```

- `inUse` names every model that does real work, a fallback too. `levels` are the reasoning levels it works at, and may be left out.
- A candidate can use tools, can reason, has room for `contextTokens`, and has a public price and no end date. What the catalog
  leaves out counts as a no.
- Some models cost more for every token of a long request. That price counts when it starts below `contextTokens`.
- `tokens` is what a typical task uses. At public prices the candidate has to be cheaper than a model in use by the share in
  `saving`, or be newer than one from the same provider and not dearer.
- A model needs a price for every kind of token in `tokens`. Some providers bill `cached` or `written` tokens as input and list no
  price for them. Name such a provider in `paidAsInput`, once somebody has read that on its price page.
- When a model in use has an end date, a newer one from its provider goes first, at any price.
- `plans` and `reviewed` name providers whose terms and handling of data somebody has read and accepted. For any other provider
  the recommendation says that this is missing.
- Optional `planModelLines` lists exact model IDs that someone has verified are versions of the same line at one provider.
  List each model at most once and keep distinct variants in separate lines. The `test` list leaves out an older version only
  when another test candidate in its line has a clearly later release date and costs the same or less for the typical task.
- Recommendations with the same canonical model ID appear once. The cheapest eligible reviewed seller represents the model.
  If no eligible seller is reviewed, the maker represents it when listed, or the cheapest eligible seller does. These
  recommendations still require a provider review. Entries without a usable canonical ID keep separate recommendations.

`market-update` is the daily run. It reads models.dev without a key and keeps the list in the file it is given. Its report has the
changes since the last good list, when that was read, and the three groups.

- **A bad day changes nothing.** When models.dev doesn't answer, or its list is empty, broken or suddenly very different, the last
  good list stays in use. The report names the problem and the command ends with an error. "Very different" means that more than a
  fifth of the models are gone, or that more than half have another price.
- If such a jump turns out to be right, delete the file. The next run then starts from the new list.
- It doesn't read OpenRouter. models.dev already lists OpenRouter's prices, and OpenRouter's terms don't clearly allow a daily read.

Without `-draft` it still starts the agent, uses up a run and takes the claim on GitHub for that time. The run counts as
held. The `config` type in `main.go` describes the settings. A task is `{"id": "owner/repository#7", "type": "fix", "difficulty": "small", "prompt": "..."}`.
`difficulty` is `small`, `large` or `sensitive`, as [the design](docs/design.md) defines them. Without it the task counts as `sensitive`. The
engine looks up whether the Priority of its issue is Urgent, and `"urgent": true` says it without the lookup. If the lookup fails, the
task counts as not urgent. Both are recorded, and they decide which option the task gets. See below.
The agent is told the repository and the issue's number, but not the issue's text.
While something of the last start is not over, it tries again every minute and starts nothing new. If you stop it, start
it again within two hours, or the claim lapses.

## Options for a type of task

Each type of task has one or more options in the settings. An option is one step, or two: the second works only if the checks of the
first fail. A step names its lane, its model and its reasoning level (`effort`). All three are required.

```json
"workflows": {
  "fix": {
    "accepted": 0.8,
    "options": [
      {"name": "small-high", "steps": [{"lane": "small-high", "model": "model-a", "effort": "high"}]},
      {"name": "small-then-large", "steps": [
        {"lane": "small-low", "model": "model-a", "effort": "low"},
        {"lane": "large-medium", "model": "model-b", "effort": "medium"}
      ]}
    ]
  }
}
```

An agent has one fixed model and one fixed level, so each pair needs a lane of its own. With several options, `accepted` is the share of
finished tasks whose result has to be accepted.

The options take turns: the next task goes to the one with the fewest finished tasks of that type. The records say how many that are, so
a restart changes nothing. Held and lost runs don't count, and a run that could not start is held. So an option that is always held keeps its turn until somebody repairs it or
takes it out of the settings. An option with another lane, model or level is a new one and starts from zero.

## What became of the drafts

`-judge` looks up every draft that is due and records it as kept, repaired or closed. Run it once a day. It only reads from GitHub.
The first look is 7 days after the draft was merged or closed, the second 30 days after it was merged. A draft that is open or not
due gets no verdict. If GitHub can't be read, nothing is recorded for that draft, the command fails at the end, and the next run asks again.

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

## Which option a task gets

Usually the `options` of a type take turns, so that they can be compared. Once some have shown that they are good enough for a difficulty,
the settings can name them as `proven`, with today's choice first:

```json
"workflows": {"fix": {"accepted": 0.8, "options": [...], "proven": {"small": [...], "sensitive": [...]}}}
```

A task of that difficulty then gets one of them, by its latest 30 results: a normal task the cheapest, an urgent one the one that is
soonest done with nine of ten tasks, and a sensitive one the one with the most accepted results. A normal task gets the one with
the most accepted results per hour of work if its plan would have some of its week left over. That is so if the harness said within the last three hours,
with a line such as `[lane] the plan's week is 12.5% used and ends 2027-01-04T00:10:57Z`, that less was used than at an even pace. An option with fewer than 30 results
can't win against today's choice, and one that falls below `accepted` is out. If all are out, the `options` take turns again.
Each failed try moves the task one difficulty up, if something is proven there.

## What a result costs

`-report` prints a table with a line for every type of task, difficulty and option, and then a suggestion for each type and difficulty. It only reads the records,
also while the engine works. It changes nothing: a new choice is a reviewed change of the settings.

- **Finished** are the tasks whose result is known: the checks failed, or the draft has a verdict. **Accepted** are those with a draft that
  was kept.
- **Per accepted** is the cost of all finished tasks, with their failed attempts, divided by the accepted ones. For a subscription that is
  its runs, and their tokens at the provider's public prices. Nobody pays that amount, it only makes two models or levels comparable.
  **Paid** is real money. The two are never added up.
- For **unmeasured** runs nobody said how many tokens they used, for example because the agent got stuck. Each counts as much as the
  option's dearest run that is known. If nobody ever said it for one of the option's models and levels, there is no suggestion.
- **9 of 10 done in** is the time in which nine of ten finished tasks had their accepted draft, with failed tries and checks. The time
  a task waited before its first run is not in it. There is a dash if fewer than nine of ten were accepted, because then the others were never done.
- **Waiting** tasks have a draft without a verdict.
- **Held** and **lost** are runs. They say nothing about a model. An agent that began and ran out of time is not held: that is a failed
  attempt, like an unusable answer. It is held if its harness had not yet named the model and the level, because then nobody knows
  which model got stuck. A harness that names them only at the end, as for Codex, never shows a stuck agent as failed.

It suggests the cheapest option that reaches `accepted`, or for sensitive tasks the one with the most accepted results. It suggests nothing while one of the options has fewer than 30 finished tasks. Of proven
options only the latest 30 tasks count for this, because the engine picks by them too. A failure is
known at once and a kept draft only after 7 days, so the accepted share starts too low and never too high.

The public prices go into the settings, in dollars per million tokens. `written` is for a provider that charges extra for writing to its cache:

```json
"listPrices": {"model-a": {"input": 1, "cached": 0.1, "written": 1.25, "output": 5}}
```

## Trying merged changes again

An open issue can be solved only once. To compare options on the same tasks, `-repeat` tries small Go changes again that are already
merged, from the commit before. [The design](docs/design.md#comparing-options) has the rule and its reasons. The list looks like this:

```json
[{
  "id": "owner/repository#7", "type": "fix", "prompt": "...",
  "base": "<the commit before the change>",
  "held": {"commit": "<the merged commit>", "files": ["app/pkg/thing_test.go"]},
  "dir": "app", "check": ["./pkg"], "skip": ["TestThatNeedsATool"]
}]
```

`dir` is the folder of the Go module, and the packages in `check` start there. The paths in `held` start at the top of the repository.
Tests in `skip` can't pass in the check image, or not every time, even with the merged change. The repository has to be public. A merged change that
touches a file no agent may change, such as `go.mod`, can't be repeated.

[tasks/fix.json](tasks/fix.json) is the list for bug fixes: 30 tasks, in the order they run.

The options are in the settings, the first is today's choice. Each is one step on a lane that is `closed`, not paid, and has
`runsPerTask` of 3 or more:

```json
"repeat": {
  "listen": ":8093", "url": "http://<engine>:8093",
  "options": {"fix": [
    {"name": "today", "steps": [{"lane": "closed-medium", "model": "model-a", "effort": "medium"}]},
    {"name": "low", "steps": [{"lane": "closed-low", "model": "model-a", "effort": "low"}]}
  ]}
}
```

- **The agent can't look the answer up.** It gets the code and the Go modules from the engine at `repeat.url`, and is told neither
  the number nor the commit of the merged change. `closed` is your word that network rules let it reach that address and its model
  only. `network/rules.yaml` shows such rules, and a test proves that they work there. A search or a page that the provider opens
  for the agent goes around them. So switch those tools off in the agent, too. A session that uses WebSearch or WebFetch ends, and
  counts as failed. The engine can't see a way that is left open.
- The agent needs `curl`, `tar`, `git` and the Go version of the check image.
- **The check** puts every `_test.go` file back as it was at `base`, adds the held-back ones, and runs `gofmt` on the changed files and
  `go vet` and `go test` on the packages in `check`, without network. If a try fails, the merged change has to pass the same check.
  Otherwise the check is to blame, and the run is held.
- **Nothing happens outside:** no claim, no branch and no draft.
- The options take turns in going first. The records hold what is done, so the same command goes on where it ended. It stops at the first run nobody
  could judge, because the reason is mostly there for the next one too. After three such runs the task is out for all options. Runs that our own
  limits or the stop switch ended don't count. More than 30 tasks in the list are spare ones for those that are out.
- The records mark these runs. `-report` shows them only with the list, and never adds them up with real work. A task whose
  entry in the list changes counts as a new one.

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
- **Network rules have to close every other way from the agent to a model.** `network/rules.yaml` shows which ones, and a test
  proves that they work there. The engine can't see a way that is left open. It only notices an agent that never used the meter at all,
  and then holds the task.
- The connection to the meter isn't encrypted, so it belongs inside the cluster.

## Checks in a cluster

With `checks.cluster` in the settings, a check is two Pods in a namespace of its own. The first may reach the internet and only downloads. The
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
The image of a plan needs `sh`, `tar` and `curl`.

## Image

`image/build.sh <name>` builds the image and starts it once without network or rights. It holds the engine, Git, the GitHub command line, and
the claim and text scripts at one reviewed commit in `/scripts`, with their own terms.

Nobody sets a version by hand. When a merged title starts with `feat:` or `fix:`, `release.yaml` makes the next version.
Its tag, such as `v1.0.0`, starts `cd.yaml`, which builds, pushes and signs `ghcr.io/devantler-tech/kturbine:1.0.0` and checks the
signature. A published image stays public.

## Test

```bash
go test -race ./...
AGENT_CLAIM=<path to agent-claim.sh> go test ./claim   # also with the real script, on a local repository
PR_BODY_CONTRACT=<path to pr-body-contract.sh> go test ./draft
CHECK_IMAGE=<golang alpine image by digest> go test ./checks   # real containers
LIVE_CHECKS=1 go test -timeout 80m -run Reviewed ./checks   # real public repositories, slow
TASK_LIST=<absolute path of a list> go test -timeout 0 -run List ./checks   # is every task fair? Slow
kagent/against-kagent.sh <checkout of kagent>   # against kagent's own endpoint; run it before every kagent update
```

## License

The source code is public under the [PolyForm Shield License 1.0.0](LICENSE): you may use, change and share it, also at work,
but not to provide a product that competes with it or with a product we provide using it.
