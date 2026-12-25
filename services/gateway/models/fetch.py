"""Download the cache's models at pinned revisions and refuse anything altered.

embed: minishlab/potion-base-8M (MIT), a table of word vectors
judge: cross-encoder/quora-roberta-base (Apache 2.0), "is this the same question?"
"""
import hashlib
import pathlib
import tarfile
import urllib.request

HF = "https://huggingface.co/"
EMBED = HF + "minishlab/potion-base-8M/resolve/bf8b056651a2c21b8d2565580b8569da283cab23/"
JUDGE = HF + "cross-encoder/quora-roberta-base/resolve/86e2599701ff4f66fba25493db9602f884f73f16/"
ORT = "onnxruntime-linux-x64-1.31.0"
FILES = {
    "embed.safetensors": (EMBED + "model.safetensors", "f65d0f325faadc1e121c319e2faa41170d3fa07d8c89abd48ca5358d9a223de2"),
    "embed.json": (EMBED + "tokenizer.json", "e67e803f624fb4d67dea1c730d06e1067e1b14d830e2c2202569e3ef0f70bb50"),
    "judge.json": (JUDGE + "tokenizer.json", "2bb1a22cfbe25b8e5a232b7fc4d7fc5073923b45724a5f813b00811bb6620f66"),
    "judge.int8": (JUDGE + "onnx/model_qint8_avx512_vnni.onnx", "f11ae2b71d9c51757c6842582352dbba3757dc56ca7ecaad09137250c59352a5"),
    "ort.tgz": (f"https://github.com/microsoft/onnxruntime/releases/download/v1.31.0/{ORT}.tgz", "cc5c72baf5ae5c8238a6841f0897227be2d02826b9cf98eaf02fdefaeeb03a57"),
}
out = pathlib.Path("out")
out.mkdir(exist_ok=True)
for name, (url, want) in FILES.items():
    urllib.request.urlretrieve(url, out / name)
    with open(out / name, "rb") as f:
        got = hashlib.file_digest(f, "sha256").hexdigest()
    if got != want:
        raise SystemExit(f"{name}: checksum {got} does not match")
with tarfile.open(out / "ort.tgz") as tar:
    (out / "libonnxruntime.so").write_bytes(tar.extractfile(f"{ORT}/lib/libonnxruntime.so.1.31.0").read())
(out / "ort.tgz").unlink()
