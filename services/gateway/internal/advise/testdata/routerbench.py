"""Prepare RouterBench for TestReplay. Usage: pip install pyarrow fsspec aiohttp; python routerbench.py <file>

RouterBench (Martian and UC Berkeley, 2024): what 11 models answered to 36,497 prompts of
public benchmarks, whether they were right, and what it cost. Read from a copy that has the
same scores in Parquet; the prompts and replies themselves are not downloaded.
"""
import collections
import hashlib
import json
import sys

import fsspec
import pyarrow.parquet as pq

SOURCE = "https://huggingface.co/datasets/lablup/routerbench-ko/resolve/3d8dd458f1f0a3809f0e79c799e8f907d66cfba3/routerbench_0shot_ko.parquet"
SUM = "b3f74cc08aadc9caf4483c014e426c5d8e4d5a8f834b5e94d2deb754c5e8554a"
f = pq.ParquetFile(fsspec.open(SOURCE, block_size=8 << 20).open())
names = f.schema_arrow.names
models = sorted(n[:-len("|total_cost")] for n in names if n.endswith("|total_cost"))
data = f.read(columns=["sample_id", "eval_name", *models, *[m + "|total_cost" for m in models]]).to_pydict()
order = sorted(range(len(data["sample_id"])), key=lambda i: data["sample_id"][i])
tasks = collections.defaultdict(lambda: ([], []))
for i in order:
    scores, costs = tasks[data["eval_name"][i]]
    scores.append([round(float(data[m][i] or 0), 3) for m in models])
    costs.append([round(float(data[m + "|total_cost"][i] or 0), 8) for m in models])
out = json.dumps({"models": models, "tasks": [{"name": n, "scores": s, "costs": c} for n, (s, c) in sorted(tasks.items()) if len(s) >= 150]})
if hashlib.sha256(out.encode()).hexdigest() != SUM:
    raise SystemExit("the data is not what it was: " + hashlib.sha256(out.encode()).hexdigest())
open(sys.argv[1], "w").write(out)
