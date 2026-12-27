# Security

Please report a problem privately, through **Security → Report a vulnerability** on GitHub. Do not open an issue. This is a one-person project with no guaranteed response time.

## What is protected, and how

| Risk | Defence |
|---|---|
| One team reads another's data | every query for a team member is limited to their team; cache entries carry the team in their address, and an answer about a caller's own affairs is never reused, even within the team; prompts of other teams do not exist to them. Tested in `test_auth.py`, `test_cache.py`, `test_registry.py` |
| A stolen database | team keys, assistant keys and sessions are stored only as hashes; passwords as PBKDF2 with 600,000 rounds. Team keys also need `KEY_PEPPER`, which is not in the database |
| Guessed passwords | 8 wrong tries per name and address in 15 minutes |
| Another site acting for someone signed in | strict cookies, and a check on where each change came from |
| A leaked assistant key | it can only read, opens nothing but the MCP server, runs out, and can be cancelled |
| Running up a bill | hard budgets that count running requests and survive a lost Redis, because each call is recorded before it is made; a daily cap for the whole platform, rates per key |
| Crowding others out | one team may hold half the places; unknown keys cause at most 20 database reads a second; bodies are limited to 20 MB and 30 seconds |
| Personal data at providers or in records | replaced before anything leaves, in every field. Strict mode also hides names, and refuses to send if it cannot check |
| A refund that is promised and forgotten | with `AGENT_MODE=production` nothing is kept in memory: no database, no agent. If the records cannot be reached during a case, the customer is told that we cannot say, not that all is well |
| A customer talking the refund agent into money | the model cannot name an amount or another order; code decides, in one transaction |
| Vulnerable dependencies | `govulncheck` and `pip-audit` on every change, security fixes proposed by Dependabot, model files and their checksums pinned |

## What is not

- **The grader hook is public** while `EVAL_HOOKS_ENABLED=true`: anyone can make a team and spend up to the daily cap. It is limited to 120 teams a minute for an address. Turn it off for real use.
- **An admin sees prompts and replies** for 3 days, with personal data replaced as far as it was found. No detector finds everything, and images are not read.
- **`CONSOLE_PASSWORD` is all-powerful** and has no second factor. There is no company sign-in.
- **Text can carry instructions.** What a customer or model wrote is shown to assistants through MCP. The tools only read, so the harm is limited to a misleading summary.
- **No outside review or penetration test** has been done, and the platform holds no certification.
