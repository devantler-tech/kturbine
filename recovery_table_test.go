package main

// Each line in sites names a function and its ordered calls in the run path.
// Review a changed path together with the cut and recovery test in its row.
var runFaults = []struct{ step, fault, restart, tests, sites string }{
	{
		"Compare chat reports",
		"Invalid or incomplete results, no eligible model or interrupted output",
		"Discard any partial output and run the offline comparison again with complete reports",
		"TestChatValue TestChatValueRejectsIncompleteEvidence TestChatValueNeedsEveryTokenCount TestChatValueRetry",
		`chat_value.chatValue|read check read score Fprintf Encode
chat_value.UnmarshalJSON|chatCount`,
	},
	{
		"Read settings and task",
		"Invalid, missing or duplicate values, unsupported repository, conflicting actions",
		"Stop before a claim, check the named input and retry",
		"TestBadSettings TestBadChoices TestRejectConflictingActionsBeforeCreatingState TestRejectRepeatedJSONFields",
		`main.main|NotifyContext command Reviewed stop Fprintln Exit
main.command|commandHelp chatValue judgeSample reportMarketChanges reportMarketCandidates updateMarket importMarketCatalog NewFlagSet SetOutput engineHelp Parse engineHelp NArg Arg checkActions read check create Create path previewJudge Now repeats compare report judge repeats run read usable Known run
main.check|paid New choice checkRepeat
main.choice|Known options
main.options|Claude
main.read|Open indirect Close NewDecoder ReadValue Kind DisallowUnknownFields Decode ReadToken`,
	},
	{
		"Lock engine and reopen claims",
		"Second engine, truncated proof, unavailable claim directory",
		"One writer. Keep previous proofs and refuse ambiguous notes",
		"TestARestartKeepsTheClaimsUntilAllAreFreed TestCloseWaitsForAClaim",
		`claim/claim.Open|open
claim/claim.open|Now Open Flock Fd Close load Close keep
claim/claim.load|ReadDir newHeld ReadFile Remove Rename path Sync
claim/claim.Close|end Close`,
	},
	{
		"Open ledgers and records",
		"Missing, read-only or locked state, bad old data",
		"Refuse new work until restored. Discard only a provable interrupted tail",
		"TestRestartAfterBlockedLedger TestALedgerIsCreatedOnceAndUsedByOneEngine TestRestartDuringVerdict TestADamagedLedgerDoesNotOpen",
		`budget/budget.openLedger|OpenFile Flock Fd Close load Close
budget/budget.Create|OpenFile Close
budget/budget.Close|Close
budget/runs.OpenRuns|openLedger Micro Micro Micro
budget/runs.Close|Close
records/records.Open|OpenFile load Close
records/records.load|Flock Fd ReadAll parse Truncate
records/records.parse|indirect indirect
records/records.Close|Close`,
	},
	{
		"Start meter and check services",
		"Missing credential, closed lane, invalid endpoint or startup failure",
		"Release local resources. No agent starts on a failed setup",
		"TestPodsUsesTheClusterItRunsIn TestOneAddressGetsFewConnections TestAPaidLane TestALaneDoesNotOpenWhileTheSwitchIsOn",
		`main.meter|New paid Listen indirect Serve
main.micro|USD
cluster.Accept|Accept SplitHostPort RemoteAddr closed Close
cluster.Close|end Close
cluster.pods|Getenv Getenv Getenv ParseIP ReadFile NewCertPool AppendCertsFromPEM JoinHostPort JoinHostPort binary binary RemoveAll Mkdir Listen indirect Serve
budget/budget.USD|Micro`,
	},
	{
		"Recover before accepting work",
		"Stop during cleanup, unavailable service, failed release",
		"Retry ending sessions, workers, work and claims in order. Never admit new work while unresolved",
		"TestRecoveryKeepsClaimThroughCleanup TestAfterAHardStop TestItTriesAgain TestRecoveryCuts",
		`main.run|end Open path Script shut micro micro micro Open path shut Open path shut OpenRuns path shut path hub pods shut OpenRun meter shut OpenRun OpenRun path Duration Add show ReadDir path IsRegular Type Remove finish insist repeat Check Delivered Urgent Fprintln pick Now Run insist SetIndent Encode
main.insist|finish Fprintln After
recovery.finish|endSession cleanWorkers left Recover unfinished release`,
	},
	{
		"Check stop file and clock",
		"Stop already present, stop during checks, clock rolls back",
		"Stop admission and publication. Leave cleanup enabled",
		"TestTheStopSwitch TestStoppedDuringTheChecks TestLedgerClockAtMidnight TestAClockSetBackDenies",
		`budget/budget.Check|check now
budget/budget.check|Add Truncate stopped
budget/budget.stopped|Stat Stat`,
	},
	{
		"Choose the option",
		"Priority unavailable, clock skew, stale plan, held run",
		"Use normal urgency if lookup fails. Use a fresh plan and completed records",
		"TestUrgentIsThePriorityOfTheIssue TestAPlanIsBehindOnlyByAFreshFigure TestTheSituationDecides TestOptionsTakeTurns",
		`draft/priority.Urgent|call
pick.pick|Behind Failed best Results Next
pick.best|Share Share Share compareCost PerHour spare share rich PerHour PerHour share
records/records.Behind|After Behind
records/records.Next|finished finished
records/results.PerHour|Hours
records/results.Results|add Micro
records/results.Worth|Micro
records/results.add|took Worth
records/results.took|Duration`,
	},
	{
		"Take task and reject redelivery",
		"Busy claim, lost race, stale GitHub after publication",
		"Never send without proof. A waiting or kept draft blocks replay",
		"TestRedeliveredTaskUsesRecordedDraft TestATaskIsNotWorkedOnWithoutAClearClaim TestATaskAlwaysHasAClaimOrAPullRequest",
		`cascade/cascade.Run|Claim Untouched Free work Free
claim/claim.Claim|newHeld run:acquire save free keep
claim/claim.newHeld|Store wall`,
	},
	{
		"Run claim helper",
		"Token fails, helper hangs, close during a call",
		"Fetch a token for each call. Wait on orderly close. A kill before saving any proof can require lease expiry",
		"TestEveryCallGetsAFreshToken TestAHangingScriptOrTokenIsEnded TestCloseWaitsForAClaim TestCloseWaitsAndLeavesTheNewestCommit",
		`claim/claim.Script|Command
claim/claim.Command|cancel token CommandContext where Environ Kill Run clean ExitCode clean clean`,
	},
	{
		"Persist claim proof",
		"Stop before rename or after acquisition or renewal, unclear return",
		"Recover complete staged proofs. Keep known renewal candidates and never retire an unproven owner",
		"TestRecoverStagedClaim TestAnUnclearRenewalKeepsBothCommits",
		`claim/claim.save|path OpenFile Write Sync Close Rename path Sync`,
	},
	{
		"Renew while working and before draft",
		"Lost claim, takeover, renewal hangs, suspended host or rollback",
		"Cancel the work when ownership is doubtful. Keep renewal evidence until release",
		"TestALostClaimEndsTheWork TestLeaseClockJump TestWorkEndsBeforeTheLease TestTheClaimsContextReachesEveryStep",
		`claim/claim.keep|indirect pause renew lose indirect pause Load wall lose
claim/claim.pause|After
claim/claim.Renew|renew
claim/claim.renew|wall run:renew Store save save`,
	},
	{
		"Inspect claimed issue and recheck before writing",
		"Missing timeline, partial branch list, moved repository, existing work",
		"Refuse work on incomplete evidence. Retry with a complete view",
		"TestUntouched TestSettleAfterACrash",
		`draft/draft.Untouched|look
draft/draft.look|call:lookQuery checkPage checkPage`,
	},
	{
		"Log start and choose next step",
		"Write fails, kill on either side of start, failed patch, infrastructure refusal",
		"No session without start. Only an actual rejection may advance to the second lane",
		"TestNoRecordNoRun TestCascade TestRecoverySequences TestRecoveryCuts",
		`cascade/cascade.work|Now Totals Save attempt Save Discard
cascade/cascade.attempt|Now Totals indirect Totals Now Check Run Now Check indirect Discard Renew Check Totals Checkpoint Publish`,
	},
	{
		"Acquire lane and count a run",
		"Lane removed or busy, crash between charges, midnight between writes",
		"Enforce the existing lane and task limits. Count the subscription on its start day",
		"TestLanesComeAndGo TestRunUsesStartDayEvenIfRecordingEndsLater TestALaneIsFreeAgainAfterItsRun",
		`budget/runs.OpenRun|Check Reserve Totals settle
kagent/kagent.Run|Claude hold free endLeftover session tokens text Collect
kagent/kagent.hold|LoadOrStore Delete`,
	},
	{
		"Note message and returned task",
		"Full or read-only disk, kill during either note, corrupt session file",
		"Keep the stable ID. A staging file cannot authorize sending. A broken saved note closes the lane",
		"TestRecoveryKeepsClaimThroughCleanup TestSessionNoteWriteFailures TestAnUnreadableNoteKeepsTheLaneClosed",
		`kagent/note.load|ReadFile path
kagent/note.save|path OpenFile Write Sync Close Rename path sync
kagent/note.sync|Open Sync Close`,
	},
	{
		"Send message and poll",
		"Drop send reply, unavailable session, unsuccessful HTTP status, lost polls, agent never answers",
		"Reconcile by message ID. A timeout counts as a rejection only for a known working model after it ends",
		"TestSessionStops TestSessionHolds TestCancellationNeedsAValidReply TestWhatIsNotStuck TestAStuckAgentFailed",
		`kagent/kagent.call|stop NewRequestWithContext Set Set Set Do indirect Close ReadAll
kagent/kagent.send|call:SendMessage save pause
kagent/kagent.ask|call
kagent/kagent.work|stop send ended fits Allowed pause ask:GetTask fits
kagent/kagent.pause|After`,
	},
	{
		"Verify agent output",
		"Model or effort changes, unknown level, missing token line, forbidden subagent",
		"Hold a mismatch and never check that patch. Missing usage remains unknown",
		"TestAnotherModelHoldsTheTask TestAnotherEffortHoldsTheTask TestSessionHolds TestTokensComeFromTheHarness TestALaneWithoutSubAgents",
		`kagent/kagent.session|Open save release forget work release models efforts ended forget end forget forget text models efforts
kagent/kagent.text|WriteString
kagent/model.efforts|said
kagent/model.fits|only efforts
kagent/model.models|said ReplaceAllString
kagent/model.only|models SameModel
kagent/model.said|text text text WriteString
kagent/model.tokens|said week
kagent/model.week|said Parse`,
	},
	{
		"Admit metered request",
		"No run, invalid request, lane stopped or wrong limits",
		"Refuse before transport. Close the run with a reason",
		"TestNothingReachesTheProviderWithoutRunBudgetOrPermission TestALaneServesOneRunAndClosesWithIt TestCostsTheMeterCannotSeeAreRefused",
		`meter/admit.admit|uniqueKeys fail read fail text fail complete fail conversation empty fail SetEscapeHTML Encode
meter/admit.check|read
meter/admit.complete|empty text text text text walk walk walk text empty empty text
meter/admit.conversation|indirect text text texts text texts
meter/admit.kinds|text text indirect check
meter/admit.list|check
meter/admit.orText|check
meter/admit.read|empty check
meter/admit.uniqueKeys|UseNumber Token More
meter/meter.OpenRun|Check stop Wait trouble
meter/meter.join|Add
meter/meter.refuse|Set WriteHeader Encode
meter/meter.request|NewRequestWithContext Set Set Set Values Set Get Set
meter/meter.worst|Micro`,
	},
	{
		"Reserve and settle durably",
		"Short write, full disk, crash before or after reserve or settlement",
		"Roll back a reported short write. Preserve ambiguous damage for repair. Charge an unfinished call conservatively once",
		"TestRestartAfterBlockedLedger TestADamagedLedgerDoesNotOpen TestLedgerClockAtMidnight TestRecoveryCuts",
		`budget/budget.append|Stat Write Truncate Sync Sync
budget/budget.Open|openLedger Settle Close
budget/budget.Reserve|now check totals append apply
budget/budget.Settle|settle
budget/budget.settle|now append apply
budget/budget.Totals|totals now
budget/budget.load|ReadBytes apply
budget/budget.apply|After`,
	},
	{
		"Forward and close paid call",
		"Stop after reservation, disconnect during upload, expired sign-in, kill after dispatch",
		"A known unsent call settles at zero. A missing receipt keeps one reservation. Remember refusal even after disconnection",
		"TestDisconnectAtDispatch TestClosingARunEndsItsCalls TestAKilledPaidCallStaysCounted",
		`meter/meter.ServeHTTP|join refuse refuse refuse Context cancel indirect AfterFunc cancel NewResponseController SetReadDeadline Now SetWriteDeadline Now refuse indirect refused refuse ReadAll MaxBytesReader indirect refused refuse admit refused refuse worst refuse Reserve refused refuse indirect Settle refuse result request refuse refuse letThrough RoundTrip result refuse indirect Close refuse result refuse Get Get Set WriteHeader Copy usage cost refuse result result refuse result
meter/meter.Write|Write Flush NewResponseController`,
	},
	{
		"Interpret provider receipt",
		"Different model, partial or failed event, canceled or unfinished reply",
		"Hold an invalid outcome. Never release allowance using incomplete usage",
		"TestInterruptedReceipt",
		`meter/observer.Write|event
meter/observer.anthropic|empty open number number number number open take number number one one one take take empty done done
meter/observer.done|nothing
meter/observer.event|indirect SameModel anthropic anthropic stopped openAI stopped openAI
meter/observer.nothing|nothing
meter/observer.number|take empty
meter/observer.one|take nothing text
meter/observer.openAI|empty open number number take take take empty open number number take empty open number done done done
meter/observer.usage|event
meter/meter.cost|Micro`,
	},
	{
		"Cancel old session and forget it",
		"Silent or failed cancellation, stopped engine, note removal blocked",
		"Close spending and keep the lane closed until a terminal answer. Release the claim only after cleanup",
		"TestSessionStops TestSessionHolds TestATaskStaysClaimedWhileItsNoteDoes TestAfterAHardStop",
		`kagent/kagent.end|stop send ended ask:CancelTask ask:GetTask ended ended pause
kagent/kagent.endLeftover|load end Free forget
kagent/kagent.Recover|hold free endLeftover
kagent/note.forget|Remove path sync`,
	},
	{
		"Collect answer and prepare Git tree",
		"No usable patch, clone failure, interrupted workspace creation",
		"Separate bad output from unavailable checks. Reap only unpublishable scratch data",
		"TestCollect TestTheLastBlockCounts TestAfterACrash TestLeftProtectsUnsettledDraft",
		`work/work.Collect|MkdirTemp collect RemoveAll Save:work.json
work/work.collect|parse clone Git run:apply git Git judge
work/work.clone|run:clone URL git run:init git Git URL git MkdirAll WriteFile indirect Git
work/work.lastBlock|FindAllStringIndex
work/work.parse|lastBlock FindAllString
work/work.judge|Git Git
work/work.run|stop CommandContext Getenv Run
work/work.Git|run git`,
	},
	{
		"Save and rediscover workspace",
		"Bad metadata, missing root, failed read or note rename",
		"List literal paths. Protect possible draft evidence until it can be read",
		"TestLeftProtectsUnsettledDraft TestDraftWriteRecovery",
		`work/work.Left|ReadDir Load Lstat RemoveAll
work/work.Load|ReadFile
work/work.Save|Create Write Sync Close Rename Open Sync Close`,
	},
	{
		"Prepare the check",
		"Missing plan, bad answer, broken base, unavailable tree",
		"Reject bad work only when the check is trustworthy. Hold a broken baseline",
		"TestABadAnswerIsRejectedWithItsReason TestAPlanHasToBeComplete TestTheGateDecides TestABrokenCheckJudgesNobody",
		`checks/checks.Check|Load repeat run run
checks/checks.source|Git`,
	},
	{
		"Create and run Docker worker",
		"Kill around create, start, copy, fetch, disconnect, check and removal. Timeout, OOM or read-only disk",
		"Check worker status and clean before releasing the task. Infrastructure failure holds the run",
		"TestWorkerStops TestCancelDuringContainerCreation TestTheGateDecides",
		`checks/checks.container|stop docker:rm Open indirect Close stop docker
checks/checks.docker|dockerTo
checks/checks.dockerTo|CommandContext Run ExitCode
checks/checks.run|source run container indirect end stop docker:network stop docker:exec stop docker:exec`,
	},
	{
		"List and reclaim old containers",
		"Truncated diagnostics, many workers, interrupted removal",
		"Read all container IDs separately. Retry until all owned workers are gone",
		"TestCleanRemovesOldContainers TestWorkerStops",
		`checks/checks.Clean|clean dockerTo:ps docker`,
	},
	{
		"Transfer sources and cache",
		"Missing or failed download, stop during transfer, read-only directory under BusyBox",
		"Abort failed transfers, clear scratch and restore nested files with their file modes",
		"TestCacheTransfer TestTheScriptsMoveTheFiles TestAfterAHardStop",
		`checks/cluster.place|MkdirTemp WriteFile RemoveAll end
checks/cluster.fetch|share share forget stop container pod
checks/cluster.ServeHTTP|NotFound ServeFile OpenFile Copy MaxBytesReader Close`,
	},
	{
		"Start and observe check Pods",
		"Kill during fetch or checks, API down, eviction, OOM, missing exit or log",
		"Hold when evidence is incomplete. Remove Pods, file grants and scratch data",
		"TestTheGateDecidesInACluster TestAfterAHardStop TestThePodsAreLockedUp",
		`checks/cluster.run|place indirect done fetch share share forget container pod container
checks/cluster.call|ReadFile NewRequestWithContext Set Set Do indirect Close Copy ReadAll
checks/cluster.pod|indirect remove stop call:pods Now After call is said said Now Since said is Since
checks/cluster.said|call
checks/cluster.container|literal literal`,
	},
	{
		"Confirm Pod removal",
		"Continuation with empty page, missing items, slow termination",
		"Keep waiting for a complete empty list with the original selector",
		"TestCleanRemovesOnlyCheckPods",
		`checks/cluster.clean|call gone call
checks/cluster.gone|stop ask After
checks/cluster.remove|gone call`,
	},
	{
		"Freeze attempt evidence",
		"Disk fills before publishing, stop before final record",
		"Stop before publishing if checkpoint fails. Restore usage and the correct attempt on confirmation",
		"TestAttemptCheckpointFailureStopsPublish TestCrashBeforeDraftRecord TestDraftConfirmationResolvesAttempt TestCheckpointDowngrade",
		`records/records.Checkpoint|write`,
	},
	{
		"Prepare body and branch",
		"Unusable text, changed tree, branch note cannot be saved, display only",
		"No remote change before validation and note. A display-only answer remains held",
		"TestNothingIsWrittenWithoutGoodTextAndWork TestDraftWriteRecovery TestTheProgram",
		`main.show|Load Body Text Git Fprintf
draft/text.Contract|CommandContext CombinedOutput
draft/draft.load|Load
draft/draft.Publish|load Body Text look branchFor open stop settle recovered save
draft/draft.save|Save
work/work.Changes|Git Git`,
	},
	{
		"Send GitHub requests",
		"Expired token, denial, incomplete data, timeout or lost answer",
		"Reload credentials per call. Keep unknown writes distinct from denials",
		"TestUntouched TestJudgeWaitsForCompleteHistory TestPublish",
		`main.token|ReadFile
main.hub|Contract
draft/draft.call|stop Token NewRequestWithContext Set Set Do indirect Close refusal ReadAll refusal`,
	},
	{
		"Create branch, commit and draft",
		"Kill on each side of each mutation, wrong commit, missing acknowledgment",
		"Match the checked tree and branch. No repeated publish. Record a confirmed draft before cleanup",
		"TestPublish TestDraftWriteRecovery TestDraftAppearsOnALaterRecoveryPass TestRecoveryCuts",
		`draft/draft.open|Changes save call:refMutation input call:commitMutation input is save call:pullMutation input is
draft/draft.recovered|noted is`,
	},
	{
		"Find draft and delete only owned branches",
		"Partial or stale read, changed owner, missing delete receipt, delayed publication",
		"Keep the workspace on uncertainty. Repeat a read after an ambiguous write. Protect another owner’s work",
		"TestSettleAfterACrash TestDraftWriteRecovery TestDraftAppearsOnALaterRecoveryPass",
		`draft/draft.Settle|load settle
draft/draft.settle|noted call:branchQuery checkPage save save call:deleteMutation input
draft/draft.noted|ReadFile`,
	},
	{
		"Record terminal outcome and discard",
		"Lost record write, interrupted final cleanup, second recovery",
		"One terminal outcome for each durable start, exact ledger delta, one draft at most. Keep work until settlement",
		"TestWorkspaces TestRecover TestStopRemovingRecordedDraft TestRecoveryCuts TestRecoverySequences TestAFullDisk",
		`cascade/cascade.Recover|Settle Totals Save Discard
records/records.Add|write
records/records.write|Stat Write Sync Truncate Sync
work/work.Discard|Remove RemoveAll`,
	},
	{
		"Give claim back",
		"Retire fails or response lost, renewed proof, another owner",
		"Release only held proofs. Retry uncertainty without taking a replacement claim",
		"TestAClaimIsRenewedAndGivenBackByItsLastCommit TestARestartKeepsTheClaimsUntilAllAreFreed TestRecoveryKeepsClaimThroughCleanup",
		`claim/claim.FreeAll|Free
claim/claim.Free|free
claim/claim.free|end run:retire Remove path
claim/claim.end|Do lose`,
	},
	{
		"Read draft and issue history",
		"Timed out, expired token, absent event or incomplete page, first or later review",
		"Leave the draft pending on incomplete evidence. A valid retry can replace a kept outcome once",
		"TestJudgeWaitsForCompleteHistory TestWhatBecameOfTheDrafts TestADraftWithTooMuchHistory",
		`main.judge|Open path indirect Close hub Waiting now Fate Judge Fprintln
main.previewJudge|Read path hub Waiting CompareFate Fprintf
draft/fate.CompareFate|readFates
draft/fate.Fate|readFates
draft/fate.readFates|call:fateQuery Add sameFates Add Add After After checkPage within within sameFates within within After sameFates`,
	},
	{
		"Save verdict and sample",
		"Locked records, read-only write, torn or complete verdict, later correction",
		"No duplicate verdict on restart. The second look updates the outcome without replacing the initial cohort",
		"TestRestartDuringVerdict TestTheLaterLookReplacesTheFirst TestJudgeRecordsRuleVersion TestJudgeSampleReadsOnly",
		`records/records.Judge|After write
records/records.Read|ReadFile parse
records/second_look.SecondLook|Shuffle shuffle shuffle shuffle
main.judgeSample|NewFlagSet Int Parse NArg Read SecondLook Encode`,
	},
	{
		"Resume separate repeat work",
		"Stopped attempt, missing check setup, interrupted cache, failed base or held result",
		"Use existing repeat records and resume logic. No live claim or draft. Preserve registered rules and arithmetic",
		"TestARepeatThatWasCutOff TestRepeats TestOurOwnLimitCountsForNobody TestARepeatInACluster TestARepeatMayNotLookTheAnswerUp",
		`repeat.checkRepeat|options
repeat.compare|Read path byType Sides set Fprintf NewWriter Fprintln Each Fprintf steps Flush Fprintf names Fprintf Fprintf names names Fprintln Fprintf Fprintln
repeat.repeats|read usable Complete
repeat.repeat|Listen HandlerFunc Load NotFound ServeFile indirect Serve indirect Close byType Next set Check tryAgain insist Encode
repeat.set|Repeats
repeat.tryAgain|Merged indirect RemoveAll Dir Dir MkdirTemp indirect RemoveAll Git WriteFile Download Store Store Run
work/repeat.Differ|Git split
work/repeat.Judged|Git split WriteString Git split Write Git run:update-index git Git
work/repeat.Merged|MkdirTemp indirect RemoveAll clone Git Differ
checks/repeat.Complete|Clean Clean
checks/repeat.Download|Judged repeatPlan source place fetch done container indirect end OpenFile dockerTo:exec Close
checks/repeat.judge|Judged repeatPlan run
checks/repeat.repeatPlan|Differ quote quote GoPlan quote quote
checks/repeat.repeat|judge judge
checks/plans.Reviewed|GoPlan GoPlan`,
	},
}
