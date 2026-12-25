"""Make the platform's own models. Only the image build runs this.

embed   minishlab/potion-base-8M (MIT): word vectors, to find similar English questions
judge   cross-encoder/quora-roberta-base (Apache 2.0): "is this the same question?"
kavach  unintellect/kavach-v1: finds names, addresses and the like
nandi   FrontiersMind/EmbeddingNandi-150M (Apache 2.0): places questions in Indian
        languages, in their own script or in English letters, by meaning

Everything is pinned, and refused if altered. The larger ones end up as 8-bit
weights in a file of their own, read from disk as needed, so that they fit a small
host: kavach and nandi together hold about 60 MB of memory instead of 600.
"""
import hashlib
import os
import pathlib
import tarfile
import urllib.request

import onnx
import torch
from onnx.external_data_helper import convert_model_to_external_data
from onnxruntime.quantization import QuantType, quantize_dynamic
from transformers import AutoModel, AutoTokenizer

from narrow import narrow

HF = "https://huggingface.co/"
KAVACH = HF + "unintellect/kavach-v1/resolve/e4ed2da4e2b212fe242145a6202417404f09d81b/onnx/"
KAVACH_FILES = {
    "model_int8.onnx": "6896de28f39bf334541f8f54ab7c5ef68ca32d4b389ce54baa9cf28f4ded8dda",
    "tokenizer.json": "6af22a5c4bc890322c365fcb77dd77c06cbb9b088ffa50db1892d5220313c495",
    "config.json": "8c3fa32032b32131f913bd96e7cf315175428f0483342c4e9e6a389aea3d8f0c",
}
# The model ships its own Python code, which we read before pinning it.
NANDI = HF + "FrontiersMind/EmbeddingNandi-150M/resolve/7bbb72aff9193062c55556adeee631f0c3057c93/"
NANDI_FILES = {
    "config.json": "7e77b1f0c19fc8716e915518fe930ea6973aa301c54f87fb084e1f51320a22d0",
    "configuration_nandi_encoder.py": "8c704706ee8d8621f934c59d68c4a98b138415bfe1f296fa7aac9d35d04e4171",
    "modeling_nandi_encoder.py": "35de5d017146823724d4dffb796a1856d7ade9b9dcc43fccbbe0aaf6acb8e921",
    "tokenization_nandi_encoder.py": "69be3a59ff48f1dc1957806a32f27a73372bf99c9b55d36a3cb8f7957bb8bb6b",
    "tokenizer.json": "4a367d1c406859eda9b84b6b651969ec10adb68a95efbd1bf80a109a98a6b157",
    "tokenizer_config.json": "6b9538367353aaa311056c926bec9669781556b801c49fb9531a7a990c5397c7",
    "model.safetensors": "a6d4dcfe57caaec3fc2b065234feecc9e74f091985f5cceb56d699b5e01011ad",
}
POTION = HF + "minishlab/potion-base-8M/resolve/bf8b056651a2c21b8d2565580b8569da283cab23/"
POTION_FILES = {"model.safetensors": "f65d0f325faadc1e121c319e2faa41170d3fa07d8c89abd48ca5358d9a223de2", "tokenizer.json": "e67e803f624fb4d67dea1c730d06e1067e1b14d830e2c2202569e3ef0f70bb50"}
JUDGE = HF + "cross-encoder/quora-roberta-base/resolve/86e2599701ff4f66fba25493db9602f884f73f16/"
JUDGE_FILES = {"tokenizer.json": "2bb1a22cfbe25b8e5a232b7fc4d7fc5073923b45724a5f813b00811bb6620f66"}
JUDGE_ONNX = {"model_qint8_avx512_vnni.onnx": "f11ae2b71d9c51757c6842582352dbba3757dc56ca7ecaad09137250c59352a5"}
ORT = "onnxruntime-linux-x64-1.31.0"  # what the Go gateway links to
ORT_FILES = {ORT + ".tgz": "cc5c72baf5ae5c8238a6841f0897227be2d02826b9cf98eaf02fdefaeeb03a57"}
out = pathlib.Path("out")


def fetch(base, files, folder):
    folder = pathlib.Path(folder)
    folder.mkdir(parents=True, exist_ok=True)
    for name, want in files.items():
        urllib.request.urlretrieve(base + name, folder / name)
        with open(folder / name, "rb") as f:
            got = hashlib.file_digest(f, "sha256").hexdigest()
        if got != want:
            raise SystemExit(f"{name}: checksum {got} does not match")
    return folder


def separate(source, name):
    """Save a model with its weights beside it, so they can be read on demand."""
    model = onnx.load(source)
    convert_model_to_external_data(model, all_tensors_to_one_file=True, location=name + ".bin", size_threshold=1024)
    onnx.save(model, out / (name + ".onnx"))
    os.remove(source)  # large, and no longer needed


class Embedder(torch.nn.Module):
    """The encoder, averaged over its words and scaled to length one."""

    def __init__(self, encoder):
        super().__init__()
        self.encoder = encoder

    def forward(self, input_ids, attention_mask):
        hidden = self.encoder(input_ids=input_ids, attention_mask=attention_mask).last_hidden_state
        keep = attention_mask.unsqueeze(-1).float()
        v = (hidden * keep).sum(1) / keep.sum(1)
        return v / v.norm(dim=-1, keepdim=True)


out.mkdir(exist_ok=True)
folder = fetch(POTION, POTION_FILES, "potion")
os.replace(folder / "model.safetensors", out / "embed.safetensors")
os.replace(folder / "tokenizer.json", out / "embed.json")
folder = fetch(JUDGE, JUDGE_FILES, "judge")
os.replace(folder / "tokenizer.json", out / "judge.json")
folder = fetch(JUDGE + "onnx/", JUDGE_ONNX, "judge")
narrow(folder / "model_qint8_avx512_vnni.onnx", "judge.onnx")
separate("judge.onnx", "judge")
folder = fetch("https://github.com/microsoft/onnxruntime/releases/download/v1.31.0/", ORT_FILES, "ort")
with tarfile.open(folder / (ORT + ".tgz")) as tar:
    (out / "libonnxruntime.so").write_bytes(tar.extractfile(f"{ORT}/lib/libonnxruntime.so.1.31.0").read())

folder = fetch(KAVACH, KAVACH_FILES, "kavach")
narrow(folder / "model_int8.onnx", "kavach.onnx")
os.remove(folder / "model_int8.onnx")
separate("kavach.onnx", "kavach")
os.replace(folder / "tokenizer.json", out / "kavach.json")
os.replace(folder / "config.json", out / "kavach.labels.json")

folder = str(fetch(NANDI, NANDI_FILES, "nandi"))
tokenizer = AutoTokenizer.from_pretrained(folder, trust_remote_code=True)
tokenizer._tokenizer.save(str(out / "nandi.json"))
model = Embedder(AutoModel.from_pretrained(folder, trust_remote_code=True, dtype=torch.float32, attn_implementation="eager")).eval()
x = tokenizer(["मेरा रिफंड कब आएगा?", "where is my order"], return_tensors="pt", padding=True)
names = ["input_ids", "attention_mask"]
free = {0: "batch", 1: "length"}
with torch.no_grad():
    torch.onnx.export(model, (x["input_ids"], x["attention_mask"]), "nandi.onnx", input_names=names, output_names=["vector"], opset_version=17, dynamo=False,
                      dynamic_axes={"input_ids": free, "attention_mask": free, "vector": {0: "batch"}})
del model
quantize_dynamic("nandi.onnx", "nandi.int8.onnx", weight_type=QuantType.QInt8, reduce_range=True, per_channel=True, op_types_to_quantize=["MatMul", "Gather"])
separate("nandi.int8.onnx", "nandi")
os.remove("nandi.onnx")
