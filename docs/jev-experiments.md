# Jev experiments: protocol

Status (2026-12-25): Jev integration is not an active mission since 2026-12-06; no new callers are built, and the one patrol battery left is progress. Owner: egret (handoff bead `gt-egret`).

Background: `docs/reference.md` describes each battery, `gt jev scorecard` grades them, and the index bead is `gt-b2gu8`. Jev is the Typesafe Choice API (`internal/jev`, model `jev-1.13.0`, pinned through 2026-11-20).

## The protocol

Every idea goes through the same seven steps, in this order. A step that cannot be filled in means the idea is not ready.

1. **Hypothesis.** One sentence a result can contradict: "Jev's answer to Q predicts outcome O better than the base rate."
2. **Log-only collection.** The battery asks and writes its answers to its log. Nothing reads them to act. A new battery or question is a bead of its own.
3. **Metric and floor.** The scorecard's rule, applied per question. The floors are the constants `minPositives`, `minNegatives`, `minFlaggedAtBest`, `minLabeled`, `minLift`, `rareBase`, `liftRatio`, `flaggedShare` and `earnMargin` in `internal/jev/scorecard/scorecard.go`; this page does not restate their values, so read them there. A noul or choice earns on lift: its precision at the best cut must beat the base rate by `minLift`, or by `liftRatio` times the base when the base is under `rareBase`, and the best cut must flag under `flaggedShare` of the labeled lines. A score question earns on the best F1 beating the base rate by `earnMargin`. Both kinds also clear the count floors.
4. **Cost per day.** Calls per day times the ledger's average, from `gt jev spend --usd-per-billion-tokens 42`. The patrol cap of 1 USD a day is shared; patrols peaked at 0.53 USD on 2026-10-29.
5. **Privacy flag.** What text leaves the machine (see "Privacy" below). An idea that sends passages, transcripts or secrets that the existing batteries do not already send waits for the scrub bead.
6. **Review date and decider.** The date the row is read. The overseer reads results and reports. The operator decides anything that acts, and sets its threshold.
7. **Decision rule.** Earning: the floor is met, so the idea may be proposed as a consumer. No-signal: enough data, no lift, so the battery is retired or reworded. Not-yet: not enough data, so keep collecting to the next review date. Three reviews of not-yet with no growth in labeled items retire the idea. The decision is written as a dated review comment on the idea's bead.

**2026-12-06:** the operator stopped the submission battery, and the town has switched it off. Jev integration is no longer an active mission, and no new Jev callers are built. The patrols stay in the code and stay opt-in. `gt done` no longer asks the submission question `claims_verified`: no polecat log showed it answering, so the check was removed (gt-ewqs7x). The submission battery's code was removed (gt-qa8dip).

### Acting-threshold policy (confirmed by the operator, 2026-11-11)

A question that earns still needs a threshold before anything acts on it. The vendor's guidance is that the threshold "scales with risk" and should be set from labeled examples and the cost of a wrong decision. The classes:

| Class | What a wrong answer costs | Bar |
|---|---|---|
| Display order | A misplaced row | Precision at the cut at least 0.5 on the question's labels (our choice) |
| Advisory flag | A person looks and moves on | At least 0.6, and a noise band from the repeat measurement (I2) around the cut |
| Extra review | Reviewer time | At least 0.6, only ever adds review, never skips it |
| Block, stop or skip | Lost or wrong work | At least 0.85, and a human confirms |

The operator confirmed these bars on 2026-11-11. They are precision at a cut, a different quantity from the vendor's examples. The vendor's examples use confidence cut-offs: route to a human below 0.5 (https://docs.typesafe.ai/confidence.md), a 0.6 floor and 0.85 for money transfers (https://docs.typesafe.ai/patterns/confidence-routing.md); neither page shows a date, both read 2026-10-30. Calibration (I1) replaces our bars with measured values.

## Privacy

Every state goes to the hosted service (`api.typesafe.ai`). The vendor states it will "still not train on your queries" (https://typesafe.ai/blog/jev-1-14, dated 2026-10-14; vendor-stated, unverified), and LangChain's integration page tells users to remove secrets first (https://docs.langchain.com/oss/javascript/integrations/providers/typesafe.md, no date shown, read 2026-10-30). What the existing batteries send, from the builders in `internal/jev/*` (read 2026-10-30; the exact text is not logged until `gt-s0tsg` lands):

| Battery | Sends |
|---|---|
| hm reranker | query and 30 passages, each cut to 800 characters |
| progress | a tail of the seat's session transcript, scrubbed |

**Decision update (read 2026-12-25):** the 2026-10-31 exception for progress ended at the 2026-11-20 read. Progress sends scrubbed input: the pod's `daemon.patrols.jev_progress` sets `scrub` true, and the scrub scope covers every sender.

Transcripts and log tails can hold a path, an id or a secret that a scrub would remove. On 2026-10-30 the operator widened the scrub scope to every sender above. The program has a measurement step before any battery is switched over, so we know the signal cost:

1. S1 builds the scrubber (a pure package). S2 adds a per-caller client switch, default off, after the request log (`gt-s0tsg`).
2. S3 sends a deterministic 2% sample of a caller's requests twice, unscrubbed and scrubbed, and logs both answer sets (answers and rule counts only). S4 reports, per question, how often the answer changes, against the repeat noise from I2.
3. A caller is switched to scrubbed input when S4 says `free` for it (at least 30 pairs, crossing share within two points of the repeat baseline). `borderline` (above two and up to five points) is the overseer's call per caller, reported to the operator: switch, or tighten the rules and measure again. `costly` (above five) goes to the operator: keep unscrubbed, or tighten the rules.
4. Order: progress (transcripts) first, then the batteries that send bead text. hm uses its own eval comparison (S5).
5. Until a sender class is scrubbed, no idea adds a new kind of text to the list: I8, I9 and N1 stay blocked on it. The dataset export below sends nothing to Jev: it reads logs the town already holds and writes ids and features only.

## Dataset for mango

Mango (the HyperCube pattern finder, `mango` rig) can mine the Jev logs for patterns the scorecard does not show. `gt jev dataset` (bead `gt-21wvf`) writes one CSV per battery question. The format was agreed with merlin on 2026-10-30 against mango's loader. `gt jev dataset --all` writes every question of every enabled battery, and the town-metrics hour runs that refresh once in each due period of the daily analysis (`gt metrics run`), so the files are at most a day old.

- Location: the town runtime's `jev-dataset` directory, files `<battery>.<question>.csv` and `<battery>.<question>.dict.md`.
- Row: one logged, answered item that has a label.
- Columns: `row_id` (opaque hash; mango ignores it), `day`, `hour`, `dow`, `model`, `answer`, `answer_band`, `confidence`, `label` (the words true or false, the mango target), `label_rule`, `label_source`, then `ans_<question>` for every other answer on the same item.
- Rules: ids and features only. No prompt, passage, title, transcript or log sample. A deny-list is a test. A categorical column with more than 15 distinct values is dropped and named in the dict. Rows are written in a deterministic shuffled order because mango infers column types from the first 100 rows. Empty cell is missing.
- Mango side: merlin runs mango on the files in a scratch database and reports patterns with the sample-size caveat. Mango never writes to the town.

The idea index and the row-adding instructions are in git history and in bead `gt-b2gu8`.
