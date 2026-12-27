"""Score what people said about review.json. Usage: python review.py <results> [<results of another reviewer>]

review.json holds 480 pairs of requests in seven Indian languages (MASSIVE 1.1, Amazon, CC BY 4.0) from the
part kept aside while the rules were made: half that the cache takes for the same, and half that it found
close and refused. Reviewers see the pairs in a random order, and not what the cache decided. A results file
is what the review page gives: a line "reviewer: name", then "hi: id=1 id=0 …" with 1 same, 0 not, 2 cannot tell.
"""
import json
import math
import pathlib
import sys

NAMES = {"hi": "Hindi", "ta": "Tamil", "te": "Telugu", "kn": "Kannada", "ml": "Malayalam", "bn": "Bengali", "ur": "Urdu"}
pairs = {p["id"]: p for p in json.loads((pathlib.Path(__file__).parent / "review.json").read_text())}


def read(path):
    said, who = {}, path
    for line in pathlib.Path(path).read_text().splitlines():
        head, _, rest = line.partition(":")
        if head.strip() == "reviewer":
            who = rest.strip()
        elif head.strip() in NAMES:
            for x in rest.split():
                k, _, v = x.partition("=")
                said[head.strip() + k] = int(v)
    unknown = [k for k in said if k not in pairs]
    if unknown:
        raise SystemExit(f"{path}: {len(unknown)} answers are about pairs that do not exist, such as {unknown[0]}")
    return who, said


def span(k, n):  # Wilson, 95%
    if n == 0:
        return "nothing"
    z, p = 1.96, k / n
    mid, half = (p + z * z / 2 / n) / (1 + z * z / n), z * math.sqrt(p * (1 - p) / n + z * z / 4 / n / n) / (1 + z * z / n)
    return f"{k} of {n}: {100 * p:.0f}% ({100 * max(0, mid - half):.0f} to {100 * min(1, mid + half):.0f})"


people = [read(p) for p in sys.argv[1:3]]
if not people:
    raise SystemExit(__doc__)
truth = {k: v for k, v in people[0][1].items() if v != 2}
if len(people) == 2:
    (a, x), (b, y) = people
    both = [k for k in x if k in y and x[k] != 2 and y[k] != 2]
    same = sum(x[k] == y[k] for k in both)
    p, q = sum(x[k] for k in both) / max(1, len(both)), sum(y[k] for k in both) / max(1, len(both))
    chance = p * q + (1 - p) * (1 - q)
    kappa = (same / max(1, len(both)) - chance) / (1 - chance) if chance < 1 else 1
    print(f"{a} and {b} agree on {span(same, len(both))}; beyond chance (Cohen's kappa) {kappa:.2f}. Only what they agree on is used:")
    truth = {k: x[k] for k in both if x[k] == y[k]}
    for k in both:
        if x[k] != y[k]:
            print(f"  to settle: {pairs[k]['a']} | {pairs[k]['b']}")
for code, name in [*NAMES.items(), ("", "All")]:
    mine = {k: v for k, v in truth.items() if k.startswith(code)}
    if mine:
        used = [v for k, v in mine.items() if pairs[k]["reused"]]
        not_used = [v for k, v in mine.items() if not pairs[k]["reused"]]
        print(f"{name}: wrongly reused {span(used.count(0), len(used))}; refused although the same {span(sum(not_used), len(not_used))}")
for k, v in truth.items():
    if v == 0 and pairs[k]["reused"]:
        print(f"  wrong: {pairs[k]['a']} | {pairs[k]['b']}")
