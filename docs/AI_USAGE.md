# AI usage log

I built this with AI assistants, which wrote most of the code under my direction. What to build, what to accept and what to send back was my call. This page says which was which.

| Tool | Used for |
|---|---|
| Claude Code | drafting the plan, writing the code, tests and documents, running load tests, fixing faults |
| A second AI assistant | one review of the code, whose findings were checked before anything was changed |

## Decisions I made, and what each changed

| Decision | What I was choosing between | What it changed |
|---|---|---|
| **Use a model for personal data, not patterns alone.** I found Kavach and asked for it in fast 8-bit ONNX form | patterns only, as first proposed | names and addresses can be hidden in English, Hindi and Hinglish, not just numbers |
| **Strict privacy had to be on the live site** | leaving it as a local option, because the free host had no room for another service | the models were made to share one small container |
| **Judge the cache on real data from recognised sources**, Indian ones included. No made-up datasets | generated examples | it is measured on Quora, Banking77, CLINC150 and Amazon's MASSIVE, and we learned that it failed on Hindi |
| **Hindi reuse had to work.** I found EmbeddingNandi and asked to use it as it is | exact repeats only, or training our own model | reworded Hindi questions are reused; no training to maintain |
| **Put scale and response time first** | more features | requests are handled in memory, and the slow parts were measured and rewritten |
| **Load-test with real providers, at 50 and then 100 streams** | simulated numbers only | the README has real results, and shows what free quotas do under load |
| **Long-term fixes, not quick ones** | patching for the deadline | budgets, privacy and restarts were redesigned, not worked around |
| **Sign-in with roles, and prompts that belong to teams** | one shared password | people see and change only what their role allows |
| **Choose models by how well they do each task, and by cost** | the team's policy and list prices alone | evals now decide which model is tried first, counting cost per right answer |
| **Test new prompt versions automatically** | starting every eval by hand | a new version is tested against the live one when it is saved |
| **Engineers must be able to bring their own test cases and their own checks** | a fixed format and exact answers only | import from CSV or JSON, and rules such as ranges and patterns |
| **Free hosting and free AI tiers only** | paid plans | shaped the architecture: small models, one container, spreading calls over providers |
| **How it looks** | the first design, which I rejected | the dashboard and agent were redesigned |

## Faults I found by using it

- The request page showed no text of what the model saw
- The assistants (MCP) page did not open in a browser
- The dashboard showed a response time I did not believe, which led to separating our delay from the AI's
- The People page refused an admin after somebody else signed in from another tab
- Test-case headings that made no sense to a reader
- Errors in the gateway's log

## How the AI's work was checked

- Every change runs the tests in this repository: contract, faults, privacy, budgets, access, crash and restore
- Claims in the README come from measurements described beside them. Where a test was simulated, it says so
- The live site was checked with real providers

## Mistakes the AI made, and how they were caught

| Mistake | Caught by |
|---|---|
| A connection lost at the wrong moment charged a team twice | the code review |
| "Not approved" was marked as a right answer for "approved" | the code review |
| Example orders grew too old to refund after a few hours | reading the code again |
| Backups made with a newer Postgres could not be restored | the restore test in CI |
| Two "improved" prompts were no better, and one cost 45% more | the platform's own evals |
| Glass in a salad was refunded as a quality problem, instead of going to a person | the final check on the live site |
| The question model went cold in quiet spells, so rewordings were missed | the final check on the live site |

## AI inside the product

The platform calls AI models at Groq, Google and OpenRouter, and runs four small ones itself: potion-base-8M and quora-roberta-base (English cache), EmbeddingNandi-150M (Indian languages) and Kavach (names and addresses). The refund agent's model picks a tool; ordinary code decides the money.
