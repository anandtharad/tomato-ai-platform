# AI usage log

This project was built with AI doing most of the typing. A person set the direction, made the choices below, supplied the accounts and keys, and is answerable for the result.

| Tool | Used for |
|---|---|
| Claude Code | planning, nearly all of the code, tests, documents, load tests and fixes |
| ChatGPT | one outside audit of the repository, in December 2026 |

## What the person decided

- To build it, for which contest, on free hosting and free AI tiers only
- To use ready-made models (Kavach for privacy, EmbeddingNandi for Hindi) and not to train any
- To judge the cache on public datasets from recognised sources, not on made-up ones
- To aim at scale and response time first
- To add sign-in with roles, and to bring in the outside audit
- To choose models by eval scores and cost, not by policy alone
- The look of the dashboard

## How the AI's work was checked

- Every change runs the tests in this repository: contract, faults, privacy, budgets, access, crash and restore
- Claims in the README come from measurements described beside them. Where a test was simulated, it says so
- The audit's findings were reproduced before being fixed; [docs/AUDIT.md](AUDIT.md) lists those that were wrong too
- The live site was checked with real providers

## Mistakes the AI made, and how they were found

| Mistake | Found by |
|---|---|
| A connection lost at the wrong moment charged a team twice | the audit |
| "Not approved" was marked as a right answer for "approved" | the audit |
| Example orders grew too old to refund after a few hours | reading the code again |
| Backups made with a newer Postgres could not be restored | the restore test in CI |
| Two "improved" prompts were no better, and one cost 45% more | the platform's own evals |
| Glass in a salad was refunded as a quality problem, instead of going to a person | the final check on the live site |
| The question model went cold in quiet spells, so rewordings were missed | the final check on the live site |

## AI inside the product

The platform calls AI models at Groq, Google and OpenRouter, and runs four small ones itself: potion-base-8M and quora-roberta-base (English cache), EmbeddingNandi-150M (Indian languages) and Kavach (names and addresses). The refund agent's model picks a tool; ordinary code decides the money.
