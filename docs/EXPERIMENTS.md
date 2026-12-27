# Experiments

Ideas that were tried on public data before anything depended on them. Most did not make it. They are written down so that nobody tries them again without knowing, and so that they can be taken up when something changes. No AI provider was called for any of them.

| Idea | Outcome | State |
|---|---|---|
| [Routing that adjusts itself](#routing-that-adjusts-itself) | right more often, three times the cost | **off**; advice on the prompt's page only |
| [A cache model of our own](#a-cache-model-of-our-own) | beaten by a simple rule | not added |
| [Newer open models for the cache](#newer-open-models-for-the-cache) | worse than the ones we have | not added |
| [Asking again and comparing answers](#asking-again-and-comparing-answers) | hardly better than chance | not added |
| [A limit for each language](#a-limit-for-each-language) | no limit was safe; it showed that Hindi was often wrong | replaced by a rule about details, which was added |
| [Names in capitals or not, at 90%](#names-in-capitals-or-not) | more wrong answers | changed to 95%, then added |

## Routing that adjusts itself

**Idea.** Treat a test score as evidence, not as the truth. Send requests to the cheapest model that is very likely to be within 10 points of the best, and follow what happens afterwards.

**Tried on** RouterBench: 11 models, 36,497 prompts of 44 kinds. 20 tests, then 2,000 requests, the same for every rule.

| | Right | Cost of 1,000 requests | Right, if the model in use gets 40% worse half way |
|---|---|---|---|
| The router as it is | 71.6% | $0.42 | 57.2% |
| Always the best scorer | 78.4% | $1.37 | 62.7% |
| Going by the tests alone | 77.9% | $1.18 | 62.3% |
| And with 3% of requests audited at random | 79.7% | $1.40 | 72.1% |

**Decision: off.** It costs about three times as much, and without audits it does no better than the best scorer. The calculation is shown on each prompt's page as advice, and never changes where a request goes.

**What did not work.** The first version learned from callers' scores as if they were test results. They are not: people choose whether to send one. It was withdrawn, and the two are now kept apart.

**Would be worth another look** once a share of real requests is judged at random. That is where nearly all of the gain is when a model changes. More in [EVIDENCE.md](EVIDENCE.md#6-routing-advice-that-knows-how-sure-it-is).

## A cache model of our own

**Idea.** Train a small model on the signals the rules already have (closeness, how sure the judge is both ways round, words in common, which rule objected), so that several weak doubts add up instead of one rule deciding alone.

**Tried on** 5,600 Quora pairs, trained on as many others.

| | Rightly reused | Wrongly reused |
|---|---|---|
| The rules as they were | 493 | 26 |
| The model | 558 | 26 |
| The rules, not minding capitals in names | 612 | 30 |

**Decision: not added.** One change to a rule brought more than the model did, and a rule can say why it refused.

**Would be worth another look** with a few thousand labelled pairs from real support traffic. Quora questions are not that, and a model trained on them would learn Quora.

## Newer open models for the cache

**Idea.** Perhaps a newer model is better at deciding whether two questions are the same.

How well each separates same from different (0.5 is chance, 1 is perfect):

| | Quora | Hindi (MASSIVE) |
|---|---|---|
| What we have: quora-roberta-base, and EmbeddingNandi for Hindi | 0.96 | 0.83 |
| redis/langcache-reranker-v2-mnrl | 0.88 | 0.63 |
| Horizon-Labs/multilingual-reranker-small | 0.81 | 0.74 |

**Decision: not added.** The first of ours was trained on Quora, which flatters it there. On Hindi, where nobody had such a head start, ours is still better.

## Asking again and comparing answers

**Idea.** Now and then, send a question to a model although the cache has an answer, compare the two, and learn how far the cache can be trusted.

**Result.** Comparing the texts tells a right reuse from a wrong one hardly better than chance: 0.60. Two good answers to one question are worded differently every time. Checking whether the stored answer fits the new question did no better: 0.57 to 0.65.

**Decision: not added.** It might work for answers that are labels, numbers or JSON, where being different means something.

## A limit for each language

**Idea.** Hindi had one limit for how close two questions must be, and every other Indian language shared another. Set one for each, from data: the lowest at which at most 5% of the reused answers are wrong.

**Tried on** MASSIVE 1.1: 4,000 requests to learn from and 4,000 kept aside, in each of seven languages.

**Result. There is no such limit.** In a crowd of similar requests, one changed detail hardly moves the closeness: this month's events and last month's, the yuan and the yen, seven o'clock and half past. Of the Hindi answers reused under the shipped rules, about one in four was wrong. Our earlier figure, 1% of lookalikes, was true and misleading: those lookalikes were picked at random, and real ones are not.

**What came of it.** A rule instead of a limit: neither question may have a word that means something and has no counterpart in the other. The words that mean nothing here were learned from the part to learn from.

| Kept aside | Hindi: reused | wrongly | Six others: reused | wrongly |
|---|---|---|---|---|
| Before | 1,080 | about 1 in 4 | 3,606 | not read; MASSIVE files 30% as different, and 11% now |
| **With the rule** | **368** | **about 17 (4.6%)** | **821** | **about 12 (1.5%)** |

"Wrongly" was counted by reading, not by MASSIVE's marks: see the README. That was done while the rules were being made, and no person has checked it yet. "About 1 in 4" is from reading 34 of 400 disputed pairs.

**Decision: added, although it reuses less.** Two thirds to three quarters of the reuse is gone, and some of it was good: of the Hindi answers rightly reused, about half. A wrong answer costs more than a call.

**What is still wrong:** mostly a question and an order about the same thing, "did I set an alarm for six?" and "set an alarm for six".

**Also tried and left out:** learning from the same data which words can stand for one another. It won back a little and learned nonsense along with it ("next" for "all"). A few plain synonyms were added by hand instead.

```bash
cd services/gateway
python internal/cache/testdata/languages.py <models> /tmp/lang          # about 20 minutes on one processor
LANG_SEALED=1 LANG_DATA=/tmp/lang go test ./internal/cache -run TestLanguages -v
```

## Names in capitals or not

**Idea.** "SAP HANA" and "sap hana" are the same name. Do not refuse a match for the capitals.

**Result.** On 13,784 pairs kept aside, right answers went from 1,202 to 1,345, and wrong ones from 64 to 74: from 5.05% to 5.21%. The condition was that this share must not rise.

**Decision: changed.** Such a pair now needs 95% certainty instead of 90%. That was chosen on other pairs, and brought 5.04% on the ones kept aside. Added. More in [EVIDENCE.md](EVIDENCE.md#3-what-the-cache-may-reuse).
