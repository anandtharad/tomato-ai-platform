"""Prepare public datasets for TestRealData. Usage: pip install pyarrow; python real.py <folder>

PAWS                  Google Research; sentence pairs reworded by machine, judged by people
Quora Question Pairs  released by Quora, distributed by NYU's GLUE benchmark; real questions
Banking77             PolyAI; real customer questions to a bank (CC BY 4.0)
CLINC150              Clinc; assistant requests written by crowd workers (CC BY 3.0)
MASSIVE, Hindi        Amazon; assistant requests localised by professional translators (CC BY 4.0)
"""
import gzip
import hashlib
import json
import pathlib
import random
import sys
import urllib.request

import pyarrow.parquet as pq

SOURCES = {
    "paws.parquet": ("google-research-datasets/paws/resolve/161ece9501cf0a11f3e48bd356eaa82de46d6a09/labeled_final/test-00000-of-00001.parquet",
                     "ae342ff12bb84b84b95f468abf5db6cb7c7bd578271299fe9c99be75b8132f4d"),
    "quora.parquet": ("nyu-mll/glue/resolve/bcdcba79d07bc864c1c254ccfcedcce55bcc9a8c/qqp/validation-00000-of-00001.parquet",
                      "efd86a539c412d74874ee451573d7bd142f56c47fe36de033b9f367d8bb0fa71"),
    "banking77.parquet": ("PolyAI/banking77/resolve/1846984189f2bc0ac51c6fc3a600fa9e1714e0c6/data/test-00000-of-00001.parquet",
                          "1f40f777c33f0edfa6c530ff84fe2878db6490838c12d22d036f626948905341"),
    "clinc150.parquet": ("clinc/clinc_oos/resolve/155b9c710419136e17307b80d0a13e68cd46b4ec/plus/test-00000-of-00001.parquet",
                         "3e60e45b25bf86543aa5df8ba4fcc674114164e6184f0197690648c2908d0102"),
    "massive_hi.json.gz": ("mteb/amazon_massive_intent/resolve/940fd47a81eaa7f2cc7b129674d945d618ac38c2/test/hi.json.gz", "0d5cdf273638aec039bc025130ffac000d33d58c9e96c908cc51444da524a8b0"),
}
out = pathlib.Path(sys.argv[1])
out.mkdir(parents=True, exist_ok=True)
rows = {}
for name, (path, want) in SOURCES.items():
    urllib.request.urlretrieve("https://huggingface.co/datasets/" + path, out / name)
    if hashlib.sha256((out / name).read_bytes()).hexdigest() != want:
        raise SystemExit(f"{name}: checksum does not match")
    if name.endswith(".gz"):
        rows[name.split(".")[0]] = [json.loads(line) for line in gzip.open(out / name)]
    else:
        rows[name.split(".")[0]] = pq.read_table(out / name).to_pylist()

pick = random.Random(7)  # the same 3,000 of each every time


def sample(name, *fields):
    chosen = rows[name][:]
    pick.shuffle(chosen)
    return [[row[f] for f in fields] for row in chosen[:3000]]


pairs = {"paws": sample("paws", "sentence1", "sentence2", "label"), "quora": sample("quora", "question1", "question2", "label")}

# The rules were tuned on part of Quora's pairs. These are others: groups of questions
# that are linked by any pair fall on one side as a whole, so nothing here was seen.
group = {}


def root(x):
    group.setdefault(x, x)
    while group[x] != x:
        group[x] = group[group[x]]
        x = group[x]
    return x


key = lambda text: text.strip().lower()
for row in rows["quora"]:
    group[root(key(row["question1"]))] = root(key(row["question2"]))
seen = {root(key(a)) for a, _, _ in pairs["quora"]}
aside = lambda text: int(hashlib.sha256(root(key(text)).encode()).hexdigest(), 16) % 100 < 40
pairs["quora_sealed"] = [[r["question1"], r["question2"], r["label"]] for r in rows["quora"] if aside(r["question1"]) and root(key(r["question1"])) not in seen]
for p in pairs.values():
    for row in p:
        row[2] = bool(row[2])
streams = {"banking77": sample("banking77", "text", "label"), "clinc150": sample("clinc150", "text", "intent"), "massive_hi": sample("massive_hi", "text", "label")}
(out / "pairs.json").write_text(json.dumps(pairs))
(out / "streams.json").write_text(json.dumps(streams))
