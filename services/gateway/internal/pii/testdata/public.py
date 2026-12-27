"""Prepare public messages for the guardrail measurements. Usage: pip install pyarrow; python public.py <folder>

Ordinary messages, in which nothing should be hidden or blocked:
MASSIVE    Amazon; assistant requests in English, Hindi, Tamil and Bengali (CC BY 4.0)
Banking77  PolyAI; real customer questions to a bank (CC BY 4.0)
CLINC150   Clinc; assistant requests written by crowd workers (CC BY 3.0)

Sentences with a topic, given by people:
SIB-200    Masakhane; news and encyclopedia sentences in 205 languages (CC BY-SA 4.0)

"dev" is for writing rules against. "test" is only for the published result.
"""
import csv
import gzip
import hashlib
import io
import json
import pathlib
import sys
import urllib.request

import pyarrow.parquet as pq

HF = "https://huggingface.co/datasets/"
MASSIVE = "mteb/amazon_massive_intent/resolve/940fd47a81eaa7f2cc7b129674d945d618ac38c2/"
SIB = "Davlan/sib200/resolve/38977a667f6fc264d5c26ec57a01e16db040b358/data/"
BANKING = "PolyAI/banking77/resolve/1846984189f2bc0ac51c6fc3a600fa9e1714e0c6/data/test-00000-of-00001.parquet"
CLINC = "clinc/clinc_oos/resolve/155b9c710419136e17307b80d0a13e68cd46b4ec/plus/test-00000-of-00001.parquet"
SUMS = {}  # filled in below


def fetch(path):
    data = urllib.request.urlopen(HF + path, timeout=60).read()
    if hashlib.sha256(data).hexdigest() != SUMS.get(path):
        raise SystemExit(f"{path}: checksum does not match")
    return data


def massive(split, lang):
    return [json.loads(line)["text"] for line in gzip.decompress(fetch(f"{MASSIVE}{split}/{lang}.json.gz")).decode().splitlines()]


def column(path, name):
    return [" ".join(x.split()) for x in pq.read_table(io.BytesIO(fetch(path)))[name].to_pylist()]


def sib(split, lang):
    rows = csv.DictReader(io.StringIO(fetch(f"{SIB}{lang}/{split}.tsv").decode()), delimiter="\t", quoting=csv.QUOTE_NONE)
    out = {}
    for r in rows:
        out.setdefault(r["category"], []).append(r["text"])
    return out


SUMS.update(json.loads((pathlib.Path(__file__).parent / "public.sums.json").read_text()))
LANGS = {"en": "eng_Latn", "hi": "hin_Deva", "ta": "tam_Taml", "bn": "ben_Beng"}
out = {
    "dev": {"ordinary": {"massive_" + k: massive("validation", k) for k in LANGS}, "topics": {k: sib("train", v) for k, v in LANGS.items()}},
    "test": {"ordinary": {"massive_" + k: massive("test", k) for k in LANGS} | {"banking77": column(BANKING, "text"), "clinc150": column(CLINC, "text")},
             "topics": {k: sib("test", v) for k, v in LANGS.items()}},
}
folder = pathlib.Path(sys.argv[1])
folder.mkdir(parents=True, exist_ok=True)
(folder / "guard.json").write_text(json.dumps(out, ensure_ascii=False))
for part, sets in out.items():
    print(part, {k: len(v) for k, v in sets["ordinary"].items()}, {k: {t: len(x) for t, x in v.items()} for k, v in sets["topics"].items()})
