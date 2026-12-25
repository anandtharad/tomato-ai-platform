"""The platform's own models, for the gateway only.

POST /detect {"texts": [...]} -> {"spans": [[[kind, start, end], ...], ...]}
    names, addresses and other personal data that patterns cannot find;
    offsets count Unicode characters
POST /embed  {"texts": [...]} -> {"vectors": [base64, ...]}
    where a question in an Indian language lies by meaning: 256 signed bytes

Text is never logged or stored.
"""
import base64
import json
import os
import socket
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

# Order numbers, amounts, dates and organisations are left alone on purpose:
# support agents cannot work without them.
KINDS = {
    "PERSON": "PERSON", "ADDRESS": "ADDRESS", "DATE_OF_BIRTH": "DOB", "SECRET": "SECRET", "BANK_ACCOUNT": "ACCOUNT",
    "PAYMENT_CARD": "CARD", "CARD_EXPIRY": "CARD", "UPI_ID": "UPI", "PHONE": "PHONE", "EMAIL": "EMAIL", "AADHAAR": "AADHAAR",
    "PAN": "PAN", "TAX_ID": "ID", "VOTER_ID": "ID", "PASSPORT": "ID", "PASSPORT_MRZ": "ID", "DRIVING_LICENSE": "ID",
    "RATION_CARD": "ID", "NATIONAL_ID": "ID", "GPS": "ADDRESS",
}
MIN_SCORE = float(os.environ.get("MIN_SCORE", "0.75"))
THREADS = int(os.environ.get("THREADS", "2"))
WINDOW, OVERLAP = 510, 64  # tokens
MAX_BODY = 4 << 20

DIR = os.environ.get("MODELS_DIR", os.path.join(os.path.dirname(os.path.abspath(__file__)), "files"))


def load(name):
    options = ort.SessionOptions()
    options.intra_op_num_threads = THREADS
    options.enable_cpu_mem_arena = False
    options.enable_mem_pattern = False
    # Weights stay in their file and are read as needed. Repacking them would be a
    # little faster, and would hold all of them in memory.
    options.add_session_config_entry("session.disable_prepacking", "1")
    return ort.InferenceSession(f"{DIR}/{name}.onnx", options, providers=["CPUExecutionProvider"]), Tokenizer.from_file(f"{DIR}/{name}.json")


session, tokenizer = load("kavach")
nandi, nandi_tokenizer = load("nandi")
with open(f"{DIR}/kavach.labels.json") as f:
    LABELS = {int(k): v for k, v in json.load(f)["id2label"].items()}
CLS, SEP = tokenizer.token_to_id("[CLS]"), tokenizer.token_to_id("[SEP]")
detecting = threading.Semaphore(max(1, (os.cpu_count() or 1) // THREADS))
# One at a time, apart from the above: a cache that misses costs a little money,
# but a privacy check that waits holds up somebody's request.
embedding = threading.Semaphore(1)
PATIENCE = 0.3  # seconds a question may wait its turn; by then its caller has moved on


class Busy(Exception):
    pass




def classify(ids):
    with detecting:
        x = np.array([[CLS, *ids, SEP]], dtype=np.int64)
        logits = session.run(None, {"input_ids": x, "attention_mask": np.ones_like(x)})[0][0][1:-1]
    p = np.exp(logits - logits.max(-1, keepdims=True))
    p /= p.sum(-1, keepdims=True)
    best = p.argmax(-1)
    return best, p[np.arange(len(best)), best]


def detect(text):
    enc = tokenizer.encode(text, add_special_tokens=False)
    found, start = [], 0
    while start < len(enc.ids):
        best, score = classify(enc.ids[start:start + WINDOW])
        previous = None
        for k, label in enumerate(best):
            name = LABELS[int(label)]
            if name == "O":
                previous = None
                continue
            begin, kind = name.split("-", 1)
            a, b = enc.offsets[start + k]
            if previous == kind and begin != "B":
                found[-1][2] = b
                found[-1][3].append(float(score[k]))
            else:
                found.append([kind, a, b, [float(score[k])]])
            previous = kind
        if start + WINDOW >= len(enc.ids):
            break
        start += WINDOW - OVERLAP
    spans = []
    for kind, a, b, scores in found:
        while a < b and not text[a].isalnum():
            a += 1
        while b > a and text[b - 1] in " \t\n,.;:()\"'":
            b -= 1
        if a < b and kind in KINDS and sum(scores) / len(scores) >= MIN_SCORE:
            spans.append([KINDS[kind], a, b])
    return spans


def embed(text):
    ids = nandi_tokenizer.encode("task: sentence similarity | query: " + text).ids[:256]
    if not embedding.acquire(timeout=PATIENCE):
        raise Busy
    try:
        x = np.array([ids], dtype=np.int64)
        v = nandi.run(None, {"input_ids": x, "attention_mask": np.ones_like(x)})[0][0][:256]
    finally:
        embedding.release()
    return base64.b64encode(np.rint(v / np.linalg.norm(v) * 127).astype(np.int8).tobytes()).decode()


JOBS = {"/detect": ("spans", detect), "/embed": ("vectors", embed)}


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        self.reply(200, {"status": "ok"})

    def do_POST(self):
        size = int(self.headers.get("Content-Length", 0))
        if self.path not in JOBS or size > MAX_BODY:
            self.close_connection = True
            return self.reply(413 if size > MAX_BODY else 404, {"error": "rejected"})
        try:
            texts = json.loads(self.rfile.read(size))["texts"]
            name, job = JOBS[self.path]
            self.reply(200, {name: [job(t) for t in texts]})
        except Busy:
            self.reply(503, {"error": "busy"})
        except ConnectionError:
            self.close_connection = True  # the caller stopped waiting
        except (ValueError, KeyError, TypeError):
            self.reply(400, {"error": "expected {\"texts\": [string]}"})

    def log_message(self, *args):
        pass


DUAL = socket.has_dualstack_ipv6()


class Server(ThreadingHTTPServer):
    # Railway's private network is IPv6; plain Docker may only have IPv4.
    address_family = socket.AF_INET6 if DUAL else socket.AF_INET
    daemon_threads = True

    def server_bind(self):
        if DUAL:
            self.socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
        super().server_bind()


if __name__ == "__main__":
    os.nice(10)  # passing requests on comes first when both share a processor
    detect("warm up")
    embed("warm up")
    port = int(os.environ.get("MODELS_PORT", "8082"))
    server = Server(("::" if DUAL else "0.0.0.0", port), Handler)
    print(f"models ready on {port}, {THREADS} threads", flush=True)
    server.serve_forever()
