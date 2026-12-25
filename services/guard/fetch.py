"""Download the Kavach model at a pinned revision and refuse anything altered."""
import hashlib
import pathlib
import urllib.request

BASE = "https://huggingface.co/unintellect/kavach-v1/resolve/e4ed2da4e2b212fe242145a6202417404f09d81b/onnx/"
FILES = {
    "model_int8.onnx": "6896de28f39bf334541f8f54ab7c5ef68ca32d4b389ce54baa9cf28f4ded8dda",
    "tokenizer.json": "6af22a5c4bc890322c365fcb77dd77c06cbb9b088ffa50db1892d5220313c495",
    "config.json": "8c3fa32032b32131f913bd96e7cf315175428f0483342c4e9e6a389aea3d8f0c",
}
out = pathlib.Path("model")
out.mkdir(exist_ok=True)
for name, want in FILES.items():
    urllib.request.urlretrieve(BASE + name, out / name)
    with open(out / name, "rb") as f:
        got = hashlib.file_digest(f, "sha256").hexdigest()
    if got != want:
        raise SystemExit(f"{name}: checksum {got} does not match")
