"""Prepare pairs of questions that people judged, for TestHumanJudgements.
Usage: pip install pyarrow; python human.py <file>

Medical Question Pairs, Curai (McCreery and others, KDD 2020): 3,048 pairs. Doctors took
patients' questions, and for each wrote one that means the same and one that only looks
it. Nothing in the cache was made or tuned with them. No licence is stated, so the pairs
are read here and never passed on.

SemRel 2024 was tried as well, for Hindi, Telugu, Marathi and Punjabi, and says nothing
about this cache: its pairs are long sentences from the news, none of which is reused, and
its Punjabi scores are upside down (sentences that are word for word the same have 0).
"""
import io
import json
import pathlib
import sys
import urllib.request

import pyarrow.parquet as pq

SOURCE = "https://huggingface.co/datasets/curaihealth/medical_questions_pairs/resolve/d91d9da9b2a843fc09ab9d48568d2a93bf58bd0d/data/train-00000-of-00001.parquet"
rows = pq.read_table(io.BytesIO(urllib.request.urlopen(SOURCE).read())).to_pylist()
pathlib.Path(sys.argv[1]).write_text(json.dumps([{"a": r["question_1"], "b": r["question_2"], "same": bool(r["label"])} for r in rows]))
print(len(rows), "pairs,", sum(r["label"] for r in rows), "the same")
