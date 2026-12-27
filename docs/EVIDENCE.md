# Evidence

What changed since commit `d0e1866` (2026-12-27), and how we know it is better. Each part gives the result before and after, the command that repeats it, what it does not show, and how to go back. Measured on one 4-vCPU container; providers are simulated unless it says otherwise. No AI provider was called for any of this.

## 1. Personal data and blocked topics

**Numbers people write in unusual ways.** 400 random numbers for each way of writing, hidden before and after:

| Written as | Before | After |
|---|---|---|
| plain, `+91` with a space, Hindi digits, Aadhaar with spaces | 100% | 100% |
| `98765 - 43210`, `98765/43210`, Aadhaar with slashes | 0% | 100% |
| nine eight seven… | 0% | 100% |
| nau aath saat… | 0% | 100% |
| नौ आठ सात… and अट्ठानवे सतहत्तर… (read out in pairs) | 0% | 100% |
| नाइन एट सेवन… | 0% | 100% |
| with "double", and half in digits, half in words | 0% | 100% |
| an Aadhaar number in Hindi words | 0% | 100% |

We chose the ways of writing, so 100% means these ways are covered, not that every way is.

**Numbers in a random mix.** The table above missed something: a person typed a number with one digit too many, and the last digit stayed in the text. So now 18,000 random numbers are each split in a random way, in figures of two scripts and words of three languages, with nothing chosen by us but the sentence around them ("Mera mobile … hai"). A number counts only if none of it is left:

| 3,000 of each | Before | After |
|---|---|---|
| ten digits, with some in words | 79% | 100% |
| ten digits, in figures only (`98 7654 3 210`) | 7% | 100% |
| one digit too many | 19% | 100% |
| a zero too many | 19% | 100% |
| with a 0 before | 83% | 100% |
| with 91 before | 86% | 100% |

These need words such as "mobile" or "my number" nearby. Without them a row of digits is left alone, as it may be marks or amounts.

**Ordinary messages must stay as they are.** 28,608 public messages in English, Hindi, Tamil and Bengali, from people who did not know about our rules:

| | Before | After |
|---|---|---|
| Changed for no reason | 0 | 0 |
| Email addresses read aloud ("john at gmail dot com") that reached the provider | all 37 that we now find | 0 of those 37 |

About 15 more messages name a mail service without a clear address ("gmail dot com" alone, or a name that is part of the sentence). They are left as they are.

**Blocked topics.** For `politics`, on sentences that people filed under politics (SIB-200, 30 sentences a language, kept aside until the lists were done):

| Language | Before | After |
|---|---|---|
| English | 8 of 30 | 18 of 30 |
| Hindi | 0 of 30 | 15 of 30 |
| Tamil | 0 of 30 | 13 of 30 |
| Bengali | 0 of 30 | 14 of 30 |

Many of these sentences are about history and war, which a team that blocks politics may not mean. Of 20,476 everyday messages that were also kept aside, the worst topic wrongly blocks 11 (0.05%).

**Speed.** Checking topics takes 0.08 ms for 1,000 characters (0.15 before). Finding personal data takes 0.43 ms (0.37 before). With 50 streams of real bank questions the gateway adds 22.5 ms at p95 (24.0 before), which is the same within the variation between runs.

```bash
cd services/gateway
python internal/pii/testdata/public.py /tmp/guard        # needs pyarrow; downloads and checks the public data
GUARD_DATA=/tmp/guard go test ./internal/pii ./internal/server -run 'Public|HoweverWritten' -v
go test ./internal/pii -run xx -fuzz FuzzFind -fuzztime 30s
```

**What this does not show**

- Topics are found by their words. A paraphrase that uses none of them gets through, and so do names of politicians that are not on the list.
- Only `politics` was measured on sentences filed by others. The lists for the other topics were checked for false alarms, not for what they miss. Tamil and Bengali words exist for `politics` alone.
- The email patterns for "example dot com" and "a. o. l." were added after seeing them in the part kept aside, so that count is not a blind one.
- A person's name or street is found in strict mode only, as before.
- A PAN spelled letter by letter in words, and numbers in words in Tamil, Bengali and other languages, are not found.

**Going back:** revert the commit. Nothing is stored differently.

## 2. Budgets that survive

**Before.** A team that had used up its budget was refused. Redis was wiped. Its spending read ₹0, and five more requests were answered. The cause was simple: Redis was the only place that knew.

**After.** Each provider call has a row in Postgres, written before the call is made, and Redis is a copy that is rebuilt from it. [The design](design/ledger.md) has the reasons and what else was considered.

Real gateways, a real Redis and Postgres, simulated providers:

| What was done to it | What must hold | Result |
|---|---|---|
| Redis wiped after a budget was used up | the team is still refused, and its spending is the same to the unit | holds |
| Redis wiped while a reply streams | the running call keeps its hold, and its cost is added once | holds |
| Gateway killed during a call, and Redis wiped too | the call is on record, and still held against the budget | holds |
| Gateway killed after the reply, before its cost was stored | the call is on record, still to be charged | holds |
| Postgres cut off | no provider is called; cached answers go on; it recovers by itself | holds |
| 150 requests, 50 at a time, on two gateways, against a budget that fits a few | what callers were told they cost = the ledger = Redis; at most one request over | holds |
| A provider refuses, goes silent, or its JSON has to be corrected | one row for each call: released, unresolved, settled twice | holds |
| The caller hangs up | what was used is charged | holds |
| Switched off and on again | what was spent in between is brought in once | holds |
| A provider answers 500 or 503, or reports an overload in a stream it has begun | the call is unresolved, with the most it can have cost; the team is not charged | holds |
| A provider's count of tokens is text, negative, two thousand million, or missing | ours is used, and marked as an estimate | holds |

The gaps between the two stores, one test for each:

| Trouble | What must hold |
|---|---|
| Postgres stores a row and its answer is lost | no call is made, one row, nothing charged |
| Writers lose their connections again and again, 7 times in 3 seconds | 600 calls, 600 rows, each closed once |
| Two checks correct one team at the same moment, 15 times | one correction, the right balance |
| A check is killed at a random moment, 25 times | the old balance or the right one, never half; the next check finishes it |
| A request is admitted in the last second of a month and ends in the next | both stores book it to the old month and the old day |
| A row is closed an hour after it was opened | Redis is corrected |
| Only tokens are held, and no money | the team counts as busy, and is left alone |
| Redis is away when a refused request gives back its hold | it is given back later, and nothing is charged |
| A hold left behind has used up a budget | it is found and undone, although the team makes no calls |

A review, and these tests, found real faults, which were fixed: refused requests could be charged after an outage of Redis, and shut a team out until the end of the month; 5xx answers were booked as certainly free; a row could name the wrong day at midnight; held tokens and late endings were not looked at; and a negative count would have given money back. Each fault was put back once to see its test fail.

Beside these, 12 rounds of 60 random steps (requests, fallbacks, endings in either order, wipes at any moment) must end with the ledger, Redis and an independent tally equal. The tests were also tried on code broken on purpose: ignoring a lost balance, not giving running calls their holds back, and closing a row twice are each caught.

The container that a small host runs passes too (`tests/topology.sh`): Postgres taken off the network and given another address, Redis wiped, a clean stop during a reply, and a backup restored, within 512 MB. In about 42,000 calls of the other tests and load runs, the check that runs every minute found no difference between Redis and the ledger.

**What it costs.** About 1 ms for a typical request, and up to 5 ms at p95, with 50 streams. Under heavier load it is more; see [SCALING.md](SCALING.md#with-the-spending-ledger).

```bash
cd services/gateway && go build -o /tmp/bin/ ./cmd/gateway ./cmd/mockllm
TEST_DATABASE_URL=postgresql://… TEST_REDIS_URL=redis://… go test ./internal/ledger ./internal/limits -v
cd ../.. && pip install -r tests/crash/requirements.txt
BIN=/tmp/bin DATABASE_URL=postgresql://… REDIS_URL=redis://… python -m pytest tests/crash    # an empty database, and a Redis that may be wiped
```

**What this does not show**

- No real provider was asked what it bills for a failed call. We take only a refusal for free, and show the rest as unknown.
- An exact amount that a provider never reported cannot be recovered by anyone. Such calls are `unresolved`: charged at the estimate if the gateway died, not charged if the provider went silent, and listed for a person either way.
- **Requests now stop when Postgres does**, for teams with a hard budget. Before, they went on.
- If Postgres itself is lost, so is the ledger since its last backup.
- A request refused before any call, or whose providers all failed, is not in the ledger, so after a wipe the *number* of requests in `/v1/usage` can be lower than it was. The money and tokens are not.
- The tests ran on one machine. Postgres across a network adds its distance to each call.

**Going back:** `LEDGER=off` and a restart. Tested in both directions.

## 3. What the cache may reuse

**Questions about oneself.** Before, "Where is my order?" was answered from the cache for the next caller of the same team. Now such questions are left out before anything is looked up.

| Read by us, on questions the rule had never met (Banking77 and CLINC150, 13,090) | |
|---|---|
| Of 100 that were refused, general after all | about 12: a saving missed |
| Of 100 that were allowed, about the caller after all | about 15: "how many PTO days do I have left", "how long until my card gets here" |
| General questions refused, among 5,745 from Quora | 0.7% |

The first version knew only orders and money, and let 10 personal questions in 60 through. It was widened, and then judged on other questions; the numbers above are from those. What still gets through matters less than it may seem: requests with tools are never cached, and without tools the model cannot know the fact either.

**Names.** "SAP HANA" and "sap hana" used to count as different, which threw away many good matches. Now the word must be there, however it is written, and the model must then be 95% sure and not 90%. "Refund for Rahul" and "refund for Priya" remain apart.

On 13,784 Quora pairs, in groups of linked questions of which none was used while the rules were made:

| | Rightly reused | Wrongly reused | Share wrong |
|---|---|---|---|
| Before | 1,202 | 64 | 5.05% (3.9 to 6.4) |
| Names at 90%, the first attempt | 1,345 | 74 | 5.21% |
| **As shipped: names at 95%, personal questions left out** | **1,281** | **68** | **5.04% (3.9 to 6.3)** |

The condition was that the share of wrong answers must not rise. The first attempt failed it and was not shipped. The 95% was then chosen on other pairs, where it added 94 right answers and no wrong one. So this set was looked at twice, and there are 4 more wrong answers in all, among 79 more right ones.

In the replays of real questions, reuse for another intent went from 23 to 5 (Banking77) and from 5 to 4 (CLINC150). The price is fewer reuses: 190 for 332, and 203 for 255.

```bash
cd services/gateway && python internal/cache/testdata/real.py /tmp/real      # needs pyarrow
CACHE_MODELS_DIR=<models> CACHE_REAL_DATA=/tmp/real go test ./internal/cache -run TestRealData -v -timeout 30m
```

`<models>` is what `python models/build.py` makes.

**Judged by doctors.** Medical Question Pairs: 3,048 pairs in which doctors wrote, for a patient's question, one that means the same and one that only looks it. They played no part in making the cache, and were looked at once.

| | Rightly reused, of 1,524 | Wrongly reused, of 1,524 | Share wrong |
|---|---|---|---|
| This cache | 74 | 3 | 3.9% (at most 9.8%) |
| Vectors alone at 0.9 | 115 | 9 | 7.3% |

It is about as often wrong as on Quora, and finds far less: doctors reword more boldly than people who ask twice.

```bash
python internal/cache/testdata/human.py /tmp/mqp.json
CACHE_MODELS_DIR=<models> HUMAN_DATA=/tmp/mqp.json go test ./internal/cache -run TestHumanJudgements -v
```

**What this does not show**

- **For Indian languages no person has checked the results.** The pairs that MASSIVE files as different were judged while the rules were being made, which is no independent check. We found no set that people had marked: DPIL (Amrita University; Hindi, Tamil, Malayalam and Punjabi) needs a signed agreement. So 480 pairs are ready to be marked by people, who do not see what the cache decided: `testdata/review.json`, scored by `testdata/review.py`. Until that is done, these figures are ours alone.
- The deciding model was trained on Quora questions, so these results flatter it. On prompts to a general chatbot (vCache's arena set, whose labels are rough) it separated same from different far less well: 0.66, where 0.5 is chance and 1 is perfect, against 0.96 on Quora.
- The rule for questions about oneself was written for support and orders, in English, Hindi and Hinglish. In other languages it does nothing.
- A team that wants such questions reused cannot switch the rule off.

**Going back:** revert the commit. Stored answers stay valid.

## 4. What was tried and left out

Two newer cache models, one of our own, two ways of checking a stored answer, a closeness limit for each Indian language (which led to a better rule), and routing that adjusts itself. All are in the [log of experiments](EXPERIMENTS.md) with their numbers.

## 5. A/B tests that can be checked at any time

**Before.** The report gave "the chance that B is really better" after 20 scores in each arm. That is right for somebody who looks once. People look again and again, and stop at good news.

**After.** It gives a range for the difference that is right at every look at once (a normal-mixture confidence sequence, after Robbins; for estimated variances, Waudby-Smith and others, 2021). The smallest difference that matters is fixed when the test starts.

Two equal models, one look after every 20 callers, up to 4,000. A false winner should come in at most 5% of tests:

| Callers sent to B | Good scores | Before | After |
|---|---|---|---|
| 50% | 50%, 80%, 95% | 63%, 65%, 65% | 1.7%, 4.5%, 1.5% |
| 10% | 50%, 80%, 95% | 56%, 57%, 60% | 2.8%, 2.2%, 3.0% |
| 90% | 50%, 80%, 95% | 56%, 58%, 61% | 1.5%, 2.3%, 2.3% |

When there is a difference, it is found:

| Good scores, A and B | To B | Found | After, on average |
|---|---|---|---|
| 80% and 90% | 50% | 100% | 515 callers |
| 80% and 90% | 10% | 98% | 1,098 callers |
| 70% and 85% | 50% | 99% | 356 callers |
| 80% and 85% | 50% | 96% of tests, within 5,000 callers | 1,904 callers |

- **The textbook formula was not enough.** With a tenth of the callers and mostly good scores it still named a false winner in 9% of tests, because a small arm that has not seen a bad score yet looks certain. Counting in two good and two bad callers that do not exist brought it to about 3%.
- **Talkative callers**: when each caller sends 1 to 12 scores and some are harder to please, false winners stay at 1.2%.
- **A broken split** (40% where 50% was asked for) is noticed after 482 callers on average, with no more than 2 false alarms in 400 tests.
- **The forecast** ("about N more callers") is on the safe side: it is made for finding the difference in 80% of tests, and that many find it in 91 to 97%.

```bash
cd services/gateway && go test ./internal/stats -v     # 2 seconds, all simulated
```

**What this does not show**

- It is simulated. No real test has run on the platform with enough scores.
- The price of looking at any time is patience: a difference of 10 points takes about five times as many callers as the old report needed to announce *something*.
- The range is exact for many callers, and only close to it for few. That is why nothing is said before 20 in each arm.
- Scores come from the callers who choose to send them. If one model's callers are likelier to, that is not corrected.
- Requests are kept for 14 days, so a longer test forgets its beginning.

**Going back:** revert the commit. The new columns do no harm.

## 6. Routing advice that knows how sure it is

**The problem.** A prompt's requests go to the cheapest model within 10 points of the best, going by a test that may have only 20 cases. That is little: a model that is right 80% of the time passes for one that is right 95% of the time in about 4 of 10 such tests.

**What was built.** Each prompt's page says which model we would use, or that there is not enough to go on. **It only watches.** Requests are routed as before.

- **Every model on the same cases.** Models fail on the same hard cases, so the cases on which two of them differ say more than their totals. The cases are drawn again and again with random weights, the same for all models (a Bayesian bootstrap).
- **Only tests decide.** Callers' scores and real costs are shown below, on their own: who sends a score is not chance, nor is which request a model gets.
- **It may say nothing.** Each model needs 20 cases that all were asked, and one is advised only from 90% sure. One that gives no answer to more than a tenth of the cases is left out, and any other missing answer counts as wrong.
- **By kind.** If the cases have a column `kind` (a language, a task, a difficulty), the page shows how each model does on each.

**A first version was withdrawn.** It pooled test results with callers' scores, forgot which cases they came from, needed evidence about one model only, and always gave an answer. A review found that.

**Is "sure" sure?** On RouterBench, some rows of a task are the tests and all its other rows the truth. Tasks kept aside, 25 draws of each:

| Tests | Advice given | Wrong when given | The first version, which always answers |
|---|---|---|---|
| 20 | 71% | 4.5% | 20.0% |
| 50 | 100% | 8.0% | 10.4% |
| 100 | 100% | 4.8% | 6.4% |

So the advice keeps its promise of at most one in ten. The single figures are rougher: where they say 96%, it was 84 to 88%. That is why the page calls them estimates.

**What following it would do.** 44 tasks each play one prompt: 20 tests, then 2,000 requests, 12 times over. Every rule meets the same tests, the same requests in the same order and the same bad luck. In brackets, the range of the difference to the router's rule, drawing whole tasks:

| Rule | Right | Cost of 1,000 requests | Within 10 points of the best | Right, if the model in use loses 40% half way |
|---|---|---|---|---|
| The router's, as now | 71.6% | $0.42 | 48% of the time | 57.2% |
| Always the one that tested best | 78.4% (+5.8 to +8.0) | $1.37 | 87% | 62.7% |
| The advice | 77.9% (+5.3 to +7.3) | $1.18 | 84% | 62.3% |
| The advice, with 3% of requests audited | 79.7% (+7.0 to +9.3) | $1.40 | 94% | 72.1% |

An audit here means that a request, chosen by chance, is sent to every model and judged. Its cost is included. If the model gets worse little by little and not at once, the figures are the same to within a point. With each task counted by its size and not alike, the four rules are right in 69.5%, 75.2%, 74.7% and 76.9%.

**Why it is not switched on**

- It costs about three times as much as the router's rule. Which of the two a team wants is not for us to assume.
- The best scorer does as well, for 16% more.
- What would help most is not a better rule but the audits, and **those are not built**. Shadow traffic already sends copies of real requests to a second model; what is missing is somebody, or something tested against people, to judge them.

```bash
cd services/gateway
python internal/advise/testdata/routerbench.py /tmp/router.json     # needs pyarrow, fsspec and aiohttp
ROUTER_DATA=/tmp/router.json go test ./internal/advise -v           # half a minute
```

**What this does not show**

- RouterBench is from 2024, in English, and none of its models are ours. Its answers were marked by exact match for some tasks and by a model for others, not by people.
- The ways in which models get worse are invented. Outages, new prices and a change in what is asked are not played.
- Nobody's real traffic looks like 44 tasks of equal size.

**Going back:** revert the commit. Nothing acts on the advice.

## 7. Following a decision

Each request keeps what the gateway knew when it decided, and its page says it in words: which models were considered and in what order, how each stood (working or resting, its price, its speed, its test results on this prompt), why the cache was not asked, or which earlier question came closest and why it was not good enough, and each call's row in the ledger. The earlier question is deleted after 3 days, like all other text.

```bash
BASE_URL=… MOCK_URL=… CONSOLE_PASSWORD=… python -m pytest tests/conformance/test_traces.py -k followed
```

**What this does not show:** only the first five models are kept, and what was true at the moment of a fallback, a second later, is in the attempts, not here.
