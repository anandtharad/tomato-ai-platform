"""Prepare requests in seven Indian languages for TestLanguages.
Usage: pip install numpy onnxruntime tokenizers; python languages.py <models> <folder> [hi ta te kn ml bn ur]

MASSIVE 1.1, Amazon (CC BY 4.0): the same requests to an assistant in each language, by
professional translators, with their details (times, places, names) marked. Two requests
mean the same if they have the same intent and details. <models> is what models/build.py
makes. Takes about 3 minutes for each language on one processor.
"""
import base64
import collections
import hashlib
import io
import json
import pathlib
import random
import re
import sys
import tarfile
import urllib.request

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

SOURCE = "https://amazon-massive-nlu-dataset.s3.amazonaws.com/amazon-massive-dataset-1.1.tar.gz"
SUM = "4cba5faa11c71437928e17cb1b9b3d8b8e727e7ea363a3a9a8045e19c0491577"
FILES = {"hi": "hi-IN", "ta": "ta-IN", "te": "te-IN", "kn": "kn-IN", "ml": "ml-IN", "bn": "bn-BD", "ur": "ur-PK"}
UNCLEAR = {"general_quirky", "qa_factoid"}  # what was asked is not among the details
EACH = 4000

models, out = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2])
out.mkdir(parents=True, exist_ok=True)
kept = out / "massive.tar.gz"
if not kept.exists():
    urllib.request.urlretrieve(SOURCE, kept)
if hashlib.sha256(kept.read_bytes()).hexdigest() != SUM:
    raise SystemExit("the data is not what it was")
archive = tarfile.open(fileobj=io.BytesIO(kept.read_bytes()))


def read(locale):
    return [json.loads(line) for line in archive.extractfile(f"1.1/data/{locale}.jsonl")]


# Ways of saying what goes without saying: "the news" and "today's news", "lights" and "lamps".
ASSUMED = {"date": {"today"}, "time": {"now", "current", "currently", "rightnow"}, "timeofday": {"now", "current", "today"}, "media_type": None, "player_setting": None, "device_type": None}


def details(row):
    return [(k, " ".join(v.casefold().split())) for k, v in re.findall(r"\[([a-z_]+) : ([^\]]*)\]", row["annot_utt"])]


def in_english(row):
    out = set()
    for k, v in details(row):
        v = "".join(w for w in re.sub(r"['’]s\b|[^a-z0-9 ]", "", v).split() if w not in ("the", "a", "an", "my", "our", "this"))
        if not (k in ASSUMED and (ASSUMED[k] is None or v in ASSUMED[k])):
            out.add((k, v))
    return row["intent"], tuple(sorted(out))


english = {row["id"]: in_english(row) for row in read("en-US")}


def translated(row):  # the same details as the translator wrote them, who may have put Pune for Boston
    kinds = {k for k, _ in english[row["id"]][1]}
    return row["intent"], tuple(sorted((k, v) for k, v in details(row) if k in kinds))


options = ort.SessionOptions()
options.intra_op_num_threads = 1
session = ort.InferenceSession(str(models / "nandi.onnx"), options, providers=["CPUExecutionProvider"])
tokenizer = Tokenizer.from_file(str(models / "nandi.json"))


def vector(text):  # as models/serve.py makes them, one at a time
    ids = np.array([tokenizer.encode("task: sentence similarity | query: " + text).ids[:256]], dtype=np.int64)
    v = session.run(None, {"input_ids": ids, "attention_mask": np.ones_like(ids)})[0][0][:256]
    return base64.b64encode(np.rint(v / np.linalg.norm(v) * 127).astype(np.int8).tobytes()).decode()


def sample(rows, partitions, seed):
    chosen = [{"text": r["utt"], "intent": r["intent"], "en": repr(english[r["id"]]), "own": repr(translated(r)), "plain": all(m["method"] in ("translation", "unchanged") for m in r.get("slot_method", []))}
              for r in rows if r["partition"] in partitions and r["intent"] not in UNCLEAR]
    random.Random(seed).shuffle(chosen)
    return [{**r, "vector": known.get(r["text"]) or vector(r["text"])} for r in chosen[:EACH]]


def unimportant(rows):
    """Words that requests of every kind use, that are seldom part of a detail, and that do
    not point to one kind: "on" and "off" are common, and matter."""
    kinds, inside, seen = collections.defaultdict(collections.Counter), collections.Counter(), collections.Counter()
    for r in rows:
        if r["partition"] != "train":
            continue
        for piece in re.split(r"(\[[a-z_]+ : [^\]]*\])", r["annot_utt"]):
            detail = piece.startswith("[")
            for w in re.findall(r"[\w\u0900-\u0DFF\u0600-\u06FF'’]+", piece.split(" : ", 1)[-1].casefold() if detail else piece.casefold()):
                kinds[w][r["intent"]] += 1
                seen[w] += 1
                inside[w] += detail
    top = lambda w: sum(n for _, n in kinds[w].most_common(2)) / seen[w]
    return sorted(w for w in seen if len(kinds[w]) >= 10 and inside[w] < 0.1 * seen[w] and top(w) < 0.4 and not w.isdigit())


words = json.loads((out / "unimportant.json").read_text()) if (out / "unimportant.json").exists() else {}
for language in sys.argv[3:] or FILES:
    rows, file = read(FILES[language]), out / f"{language}.json"
    known = {r["text"]: r["vector"] for part in json.loads(file.read_text()).values() for r in part} if file.exists() else {}
    data = {"calibrate": sample(rows, {"train"}, 1), "sealed": sample(rows, {"test", "dev"}, 2)}
    words[language] = unimportant(rows)
    file.write_text(json.dumps(data))
    (out / "unimportant.json").write_text(json.dumps(words, ensure_ascii=False, indent=0))
    print(language, {k: len(v) for k, v in data.items()}, flush=True)
