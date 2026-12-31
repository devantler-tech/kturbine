# Design

## In short

- KTurbine, called the engine below, is a small Go program above kagent. It chooses the workflow and the models for each task
  and starts the matching kagent agent. A **lane** is one such agent with one fixed model, one fixed reasoning level and one way of
  paying.
- **Subscriptions** do the work first, through the providers' own tools. They give the most for the money.
- Calls that cost money per token go through the engine's own **meter**. It reserves the most a call can cost and refuses it if
  that would cross a limit.
- The checks of the repository decide if work is good, never a model's opinion.

## Direction

KTurbine is to give every task of every coding agent the option that is proven best for it: **which provider, which model, which
reasoning level, and whether a subscription or a paid call does it.** It has three parts:

| Part                                 | What it does                                                                                   | Today                                                                                                          |
|--------------------------------------|------------------------------------------------------------------------------------------------|----------------------------------------------------------------------------------------------------------------|
| **The choice,** before a task starts | Picks one of the proven options, by difficulty, urgency and what is left of each plan          | The engine [chooses](#which-option-does-a-task-get) among reviewed options. Each lane fixes a model and level. |
| **The harness,** inside each run     | Carries the choice out, paces a subscription, and saves notes while the agent works            | In `devantler-tech/platform`, in every scheduled run                                                           |
| **The scoreboard,** outside the runs | Keeps what was accepted, how fast and at what cost, for every provider and way of paying alike | Here, tested with scripted answers                                                                             |

- **Why the choice is not only inside a run:** a run can change its level between two tasks
  ([#50](https://github.com/devantler-tech/kturbine/issues/50)). But it signs in to one provider and pays in one way, so anything else
  means another agent. That choice falls before a run takes the task
  ([#51](https://github.com/devantler-tech/kturbine/issues/51)). Paid calls keep their meter.
- **Why a harness at all:** agents that choose their own tasks gain nothing from an engine beside them.
- **Why the scoreboard is separate:** one run cannot see the others, and an agent must not judge its own work.
- **Not tied to kagent:** what only kagent needs stays in a small part of its own. If KTurbine ever has to do kagent's work too, that
  is a decision of its own ([#9](https://github.com/devantler-tech/kturbine/issues/9)).
- **What may go:** the claims and the drafts of its own, because the daily agents have both. The first comparison helps to decide it
  ([#48](https://github.com/devantler-tech/kturbine/issues/48)).

The rest of this page describes what is built, and says so where something is not.

## Fixed points

1. The engine only decides which models do a task and how. It does not decide which work matters.
2. Review, green checks and drafts first stay as they are. The engine adds no gate and removes none.
3. Learning only changes the choice of models and workflow, and only by a reviewed pull request.
4. Each agent has one fixed model and one fixed reasoning level. How hard a model thinks changes the price and the result about as
   much as the model does, so the two are always chosen, checked and recorded together.

## How a task runs

Choosing happens once per task, above kagent. A router between an agent and a model sees single requests. It cannot see
subscription lanes, which must use the providers' own tools, and it does not know whether the task succeeded.

1. The engine takes a task that has checks a machine can run.
2. It chooses among the proven options for the task. Without a qualifying option, the reviewed workflows take turns.
   - **Single:** one model. The default until results show something better.
   - **Cascade:** a cheaper model, then a stronger one once if the checks fail, with the evidence.
   - **Critique:** another provider's model reads the draft. Not built.
3. It starts the kagent agent of that lane and waits.
4. The agent only answers with a patch: it needs no right to write anywhere. The engine turns the patch into a Git tree, checks
   that tree in a container without network or credentials, commits the same tree through GitHub's API, and opens a draft.
5. An unusable answer is a failed attempt, like failed checks. So is an agent that ran out of time after its harness named the model
   and the level. Otherwise a model that gets stuck would look better than it is.
6. A provider, budget, sign-in or checks failure **holds** the task. It never leads to a dearer model. The
   meter remembers when it or the provider refused a call, because an agent that was refused can still
   end as if it had finished.
7. It records task type, workflow, models with their levels, tokens, cost, time and outcome.

The report suggests a change. A person or an agent makes it, in a reviewed pull request.

## What value means

**Value is good work, delivered again and again, in the time it is needed, for the least full cost.** It is measured on our own
results. A provider's claims and public rankings only help to choose what to test.

| Question              | Measure                                                                                                   |
|-----------------------|-----------------------------------------------------------------------------------------------------------|
| 1. Is it good?        | A result is **accepted** when its change is merged and not reverted or repaired within 7 days             |
| 2. Is it consistent?  | At least 24 of the last 30 finished results were accepted. The latest ones count, not the best ones       |
| 3. Is it in time?     | The time in which 9 of 10 tasks had a usable draft, counted from the start and with failed tries included |
| 4. What does it cost? | The full cost per accepted result: failed attempts, retries, reviews and later repairs count              |

The first two are a minimum. An option below it is out, however fast or cheap it is. Without that, "always use the cheapest model"
would win while leaving work undone.

- An accepted result is looked at again after 30 days. A repair is found by its title and by naming the draft or its issue, never
  by a model's opinion.
- The time ends at a usable draft, not at a merge, and a step up after a failed try is part of it. If fewer than 9 of 10 tasks got a
  usable draft at all, the option has no such time and can't be picked for an urgent task. If no proven option has one, the
  task counts as normal, because a proven option is still better than an unproven one.
- Waiting for a review or for a free check is part of the task's time, but no model changes it. So it is recorded apart from the
  time to a usable draft, and options are not compared by it.
- On a subscription every run looks equally dear, whatever model and level it used. So the tokens of each attempt are recorded and
  weighed with the provider's public prices. That is a measure and not money, so it is never added to what a paid lane spent. The
  two are compared only as [described below](#subscription-or-paid-calls).
- A quick, cheap and correct change that nobody needed has no value. Which work matters is decided before the engine starts, by its
  effect on the business.

### Which option does a task get?

An **option** is a provider's model with a reasoning level, on a subscription or as paid calls. Only options proven for this kind of
task and this difficulty can be picked. No model is ruled out by its name: whether a dear one is worth it is for the results to show.
The situation then decides:

| Situation                                                         | The option with                          |
|-------------------------------------------------------------------|------------------------------------------|
| **Urgent:** the task's Priority is Urgent                         | the shortest time to a usable draft      |
| **Allowance left over:** the plan is behind its pace for the week | the most accepted results per hour       |
| **Normal:** everything else                                       | the lowest full cost per accepted result |

If several situations fit, the upper one counts. An urgent task never waits for a cheaper option, and still never gets one that isn't
proven. What a plan has left at its reset is lost, so saving it gains nothing. What is scarce then is time, so the results per hour
count.

**Difficulty** is read before the start, from facts a machine can check. If a fact is missing or two levels fit, the harder one counts.

| Difficulty    | The task                                                                                                             |
|---------------|----------------------------------------------------------------------------------------------------------------------|
| **Small**     | names its cause, stays in one repository and within the size limit of its kind, and has a test that shows it is done |
| **Large**     | is outside one of these limits: the cause is unknown, or several parts have to change together                       |
| **Sensitive** | touches customer data, sign-in, access, money or stored production data, whatever its size                           |

- **A failed try moves up.** The next one goes to an option proven for the next harder level.
- **A sensitive task** gets the option with the most accepted results, in every situation. Price and speed don't count.
- **No evidence, no change.** Until a kind of task and a difficulty have 30 results of their own, today's choice stays. Results of
  small tasks say nothing about large ones.

### Subscription or paid calls?

Both are options like any other, with the same measure of a good result. Their costs differ in kind, so there are two questions:

1. **For one task:** what is left of a subscription costs nothing more. So a proven subscription option goes first. A paid one is
   picked when no subscription option is proven for the task, or when an urgent task would have to wait for one, and only within the
   limits of the meter.
2. **For what to have at all:** what does a plan cost for each accepted result, and what would the same results have cost as paid
   calls? A plan that is hardly used is dear, however cheap each run looks. This is looked at before a plan is renewed or when prices
   change ([#18](https://github.com/devantler-tech/kturbine/issues/18)), and only people buy or cancel.

The engine does not choose between the two by itself yet.

### Who changes the options?

The proven options are in the reviewed settings. The engine picks among them for each task, and never adds one by itself. Each record
names the difficulty, the situation and the option, so the next look at the results can show whether the choice was right.

**Not built yet:** whoever hands over a task says its difficulty. The engine doesn't check it. The steps are in [#36](https://github.com/devantler-tech/kturbine/issues/36).

## Comparing options

The offline market report compares two saved catalogs and shows public observations by provider and
model. The importer converts saved models.dev and OpenRouter catalogs into that format. OpenRouter
observations use OpenRouter's own model identifiers and base text token rates. Advertised tool calling,
reasoning support and context size remain observations. Missing capability fields stay unknown. Check
the provider documentation before selecting an experiment. `market-candidates` picks what is worth a test with fixed rules from a
reviewed file. Models.dev's canonical ID can group recommendations for the same underlying model.
Each representative uses its own seller's eligibility, price and review status. When two test candidates
belong to a reviewed model line at a provider with a plan, the newer version takes the older version's
place if its release date is clearly later and the typical task costs the same or less at public prices.
A public price only decides what gets tested.
`market-update` reads models.dev once a day and keeps the last good list when that fails or the list is suddenly very different. The workflow settings
and accepted-result comparisons govern which options run.

Options are compared per kind of task, in two stages. The rule below was
written before the first result. Changing it later needs new tasks.

**Stage 1, repeated tasks.** Small changes that are already merged are tried again from the commit before, with their own tests
held back. Every option gets the same tasks, so nobody is lucky with easy ones. A try is accepted when the held-back tests pass,
and with them every other test of those packages that passes in the check image with the merged change. Tests that can't pass
there, because the image lacks a tool, are named in the task beforehand.

- Stage 1 shows that an option can carry out an exact order. It doesn't show that it finds the cause by itself, or that a reviewer
  would take the change. So it only sorts out options that are not good enough.
- The change was merged after the training cutoff the provider states for each model.
- The agent can't look the answer up: no GitHub, no web search, no module proxy, and no later commits in its workspace. Go and the
  modules it needs are already there.
- `_test.go` files the agent added or changed are taken out before the held-back ones go in. Its other files stay.
- The options take turns in going first, so that none always gains from a warm cache.
- These runs take no claim, open no draft, and are never added up with real work.

**Stage 2, real work.** An option that passed takes turns with today's choice on new tasks, as they really arrive. The engine
picks the option before anyone reads the task. Here a result is accepted as defined under "What value means".

**The rule.** An option is better than today's choice for a kind of task when all of these hold after 30 finished tasks:

| Question           | Needed                                                                        |
|--------------------|-------------------------------------------------------------------------------|
| Is it good enough? | At least 24 of 30 accepted                                                    |
| Is it as good?     | Stage 1: at most 2 more tasks lost than won against today's choice            |
|                    | Stage 2: at most 2 fewer accepted than today's choice in its own 30           |
| Is it cheaper?     | The cost of an accepted result, failed tries included, is at least 20 % lower |
|                    | Stage 1: it was also cheaper in more than half of the tasks                   |

- An option that passes the first two questions in both stages is **proven** for that kind of task and difficulty. The third one decides
  whether it becomes the normal choice. It becomes the choice for urgent tasks if 9 of 10 tasks had their usable draft at least 20 %
  sooner than with the option used for them until then.
- Among several that pass, the cheapest wins. If two are within 20 % of each other, the one with more accepted results wins.
- An option stops at its 7th failure, because it can no longer reach 24. Nothing is declared better early.
- If both reach 29 or 30, the report says "no difference seen", not "as good".
- If today's choice doesn't reach 24 itself, nothing is chosen, and the tasks and checks are looked at. A task may then be removed
  only for all options, with the reason written down, and the whole set runs again.
- The list of tasks, with their texts and `skip` entries, is committed before the first run.

**Held runs** don't count and are repeated. The engine decides that before the check runs, and only for these reasons: the run
didn't start, the provider refused it or ran into a limit, another model or level answered, or the machine or the check itself
broke. Running out of time, giving no answer or giving one that can't be used is a failure. A task is repeated at most twice per
option. After that it is removed for all options. The report shows the number of repeats.

**What 30 tasks can show.** If today's choice solves 90 % and an option is just as good, the first two rows let it through in
about 83 of 100 comparisons. An option that solves only 75 % still gets through in about 19, and one with 70 % in about 8. That is
why passing stage 1 changes nothing in production yet.

**Cost on a subscription.** Every run counts the same there, so runs can't tell two levels apart. The report weighs the tokens a
run used (input, cached, written, output) with the provider's public price list. That is a weight for comparing, not money
spent. Options are compared within one provider first, because two subscriptions don't count use the same way.

**From result to production**, one step at a time, each a reviewed change that one revert takes back:

1. KTurbine's own settings, for that kind of task.
2. One daily agent gets the new model and level. The old setting stays ready, and its last 30 results are the comparison.
3. The other agents on that subscription follow once 30 of its results meet the rule.

If fewer than 24 of the last 30 are accepted, the old setting comes back at once, and the reason is looked for afterwards.

**Look again** when a provider changes a model, a level or a price, when the agents' instructions or the size limits change
much, and otherwise after every 30 more finished tasks.

## Is the measure itself right?

A weak measure is worse than none, because it makes a step back look like progress. So the measure has to prove itself, as the
options do. Until it has, no option is switched automatically. The remaining steps are in [#57](https://github.com/devantler-tech/kturbine/issues/57).

| What can go wrong                                                       | What shows it                                                                                                                                                                                                     |
|-------------------------------------------------------------------------|-------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------|
| The judge accepts bad work or refuses good work                         | **Known cases:** the judge must reject known bad work and must refuse no more known good work than the previous version                                                                                           |
| A verdict is wrong and nobody notices                                   | **A second look:** after every 30 finished results, 10 accepted ones, drawn at random, and the failed ones, at most 10 of them, are read again by an agent of another provider. It isn't told which option it was |
| A weak option was lucky, which gets likelier with every candidate tried | **A second win:** before a switch, the winner has to pass again on tasks no candidate has seen. One set of tasks judges at most five candidates                                                                   |
| The tasks got easier, not the option better                             | **Both at the same time:** after a switch, 1 of 10 normal tasks still goes to the former option. Urgent and sensitive tasks never do                                                                              |
| The switch didn't bring what the comparison promised                    | **A promise:** each switch writes down beforehand what it should bring, and is checked after 30 results and after 30 days. The share of kept promises is the grade of the measure                                 |
| The numbers get better and the work doesn't                             | **Numbers that don't decide,** shown beside the verdict: review findings, removed or weaker tests, the size of changes, changes per issue, and faults that users met                                              |

The first [audit fixtures](../draft/testdata/repair-audit.json) replay confirmed fixes from
[devantler-tech/monorepo#4838](https://github.com/devantler-tech/monorepo/issues/4838#issuecomment-8146621158).
The tests also move each repair outside the seven-day window to check that it leaves the original verdict alone.
The [kept fixtures](../draft/testdata/kept-audit.json) replay two changes checked against their public histories
at seven and thirty days. The candidate rule's Bug fixtures replay two regressions explicitly linked to their changes
by a same-repository Bug published inside the first window. The Bug and its reference must both appear inside the window,
and the latest edit must be no later than its end. A reference only in a comment cannot supply that evidence.

**When the measure fails.** Few failures, or none, are no reason to skip the second look: the accepted results decide. If the
second look finds more than 2 wrong verdicts among the 10 accepted results, if it is missing, or if it is older than 60 results,
nothing switches automatically and today's choices stay. If one of the numbers that don't decide gets clearly worse while the
verdict gets better, the switch waits until the reason is known.

**How the measure gets better:**

- Every wrong verdict that is found becomes a known case, so the same mistake can't come back. The second look finds faults in the
  rules. It never corrects a single verdict, because then a model's opinion would decide.
- Newly recorded draft verdicts carry the judge's rule version. Earlier verdicts have no recorded version. A new version runs
  beside the old one on the same results. It takes over only if it makes fewer mistakes on the known cases and on the results
  that were read again.
- `-judge-preview` shows both rule versions for the due drafts without recording a verdict. The independent second look
  supplies the expected results before the candidate can take over.
- `judge-sample` prepares the second look from complete groups of 30 first draft verdicts, in the order the ledger
  recorded them. A later verdict on the same draft leaves its original group intact. The sample contains only
  mixed pull request references. Another provider still has to read them independently before the review counts.
- Then the last results are judged again with the new version. A switch it wouldn't have made is tested again.
- The measure never changes during a comparison, and never together with an option.
- A minimum, such as 24 of 30, can go up with a reviewed change. It goes down only when the maintainer says so.

**Delivery speed.** The time to a usable draft compares options. For people who wait, the whole way counts: from the moment work could
start until it is live. That is measured apart, stage by stage, because most of it is waiting that no model changes. The longest wait
is shortened first, and the share of accepted results must not fall because of it. See [devantler-tech/monorepo#5803](https://github.com/devantler-tech/monorepo/issues/5803).

## Nothing runs twice or unseen

Two things keep a task from being worked on or paid for twice. The engine takes the same claim every other agent takes
(`agent-claim`), and the money limit belongs to the task's ID, so it covers every later try too.

A session may never run on unseen. The engine writes it down before kagent gets it. A lane stays closed until kagent has said that the
lane's last session is over, also after a crash. Until then its meter is closed too, and the engine does not give the task back.
kagent knows a message it has seen and starts nothing twice, as long as the engine keeps the same identity and the same agent.

The shared claim lapses after two hours, so the engine renews it every 20 minutes, also after a crash, until it is given back. If the claim
is lost, the clock moves behind the last renewal or 100 minutes pass without a renewal, the work ends and counts as held. Every renewal gives `agent-claim` a new commit,
so the engine keeps one proof of its own and looks up the current commit when it gives the claim back. A claim that is gone counts as given back.

A task always has a claim or a pull request. After taking the claim, the engine checks that no pull request exists. When the checks
pass, it renews the claim, opens the draft, and only then gives the claim back. If one of these fails, the work is held.
Startup recovers a complete claim note even if the engine stopped just before renaming it. If the helper changed the claim
but no proof reached disk, the task may have to wait for the lease to expire. Never remove an unknown claim.

**After a crash.** A checkpoint before live publication preserves the attempts without counting a second run.
Keep the [records version](engine.md#recover-after-a-stop) in mind when upgrading.
Finished work stays on disk until its record names the draft, with a note of the branch it was to be published on. Every
run has its own branch name with a random part, noted before the branch is made, so whatever has that name comes from this run. At the next
start the engine looks on GitHub for it: a draft that was opened gets its record, also if people have changed or closed it since.
An empty branch or one with only that work is removed, and the run without an end is recorded as lost, with its cost.
The order is: end old sessions, remove old check containers, settle the work, give old claims back, start. If one of these
fails, the program tries again every minute and keeps renewing the claims, until it works or it is stopped.
Only a saved session note permits a send. Startup removes unfinished note writes, even for lanes removed from the settings.

**The stop switch** stops new sessions, ends running ones and stops drafts. It does not stop the clean-up. If the engine died before it knew
whether kagent got a message, the clean-up sends it again to learn the session, and cancels it.

## What a pass does not show

The checks run the tests that are there. An agent may not delete a test, add or change a Go module file, or touch anything whose
name starts with a dot, because each of these can make checks pass without a sign. It can still weaken a test it changes, or add
one that ends every test run at once, so review has to look at new and changed tests.

## The budget

Subscriptions come first, then paid calls up to the limit, then stop. There are four lines of defence:

1. **Provider:** a workspace or project of the engine's own, with a hard limit and no top-up. A provider's limit can lag, so it is only the last line.
2. **Engine:** a number of runs a day for subscription lanes, and the meter for API lanes, with limits per month, day and task.
   Only the meter may be able to reach the model for the engine's agents. Without that network rule it limits nothing.
   The meter runs inside the engine, because one ledger may have only one writer.
3. **Doubt means stop:** a missing price, ledger or stop switch, a clock set back, or a call dearer than its reservation.
4. **Stop switch:** one setting stops new tasks and paid calls.

A subscription run counts on its UTC start day. A paid call counts when it ends. If a restart finds a reservation without
a receipt, it charges the full amount once on recovery. A clock set back across midnight stops new work.
If the ledger cannot be read, keep the original and restore the complete history before restarting. Never start with an empty file.

How the meter counts:

- Every call has to fit at its worst case into what the task has left. So a limit is about what could be spent, not what is.
- It counts one token per byte, which is far more than real, 36,000 tokens for each image to OpenAI, and the whole tool wherever a
  request refers to one.
- Cancellation before dispatch costs nothing. After dispatch, a broken call, server error or incomplete usage report keeps the full
  reservation. Only a clear final receipt can reduce it, unless the provider confirms the request never ran.
- A different model answering holds the task. A provider refusal still counts if the agent disconnects before it sees the answer.
- An answer that reaches the lane's own output limit holds the task, even if the agent then goes on.
- Claude Code's own summary of a long session starts a new conversation for the meter. A call that failed just before it, and was never repeated,
  holds the task.

The meter refuses what it does not know, and a refusal holds the task. So the agents need these settings:

| Agent       | Setting                                                 | Because                                                         |
|-------------|---------------------------------------------------------|-----------------------------------------------------------------|
| Codex       | web search off, provider name not "OpenAI"              | with that name it asks for a compaction the meter does not know |
| Codex       | sub-agents allowed, on the lane's model                 | recorded and admitted                                           |
| Claude Code | every model setting pinned to the lane's model, no PDFs | side calls to another model are refused                         |

## Reuse or build

| Need                                | Choice                               |
|-------------------------------------|--------------------------------------|
| Running agents, sandboxes, sign-ins | kagent                               |
| Drafting, review, merging           | the repositories' own rules and CI   |
| Choosing, judging, recording        | the engine                           |
| Stopping paid calls beforehand      | the meter, needed only for API lanes |

If the cascade is not cheaper at the same acceptance rate after 30 tasks, it goes and a single model stays.

## Value depends on the work

A coding change has time to run tests and prove itself after merge. A chat
answer needs to be right while the person is still waiting. Compare recorded
trials for that use separately. Require all critical answers, a minimum total
and a maximum 95th percentile response time. Rank eligible models by correct
count, then lower latency, then fewer weighted tokens for that same number
of correct answers. Break exact ties by model name. The comparison never
starts a session, calls a judge, changes a budget or enables a fallback.
