#!/usr/bin/env python3
"""Make the model files of the search model pack out of the files of the model.

usage: convert.py MODEL_DIR OUT_DIR

MODEL_DIR is a copy of nlpai-lab/KURE-Sparse-nano-inference-free at the commit named in COMMIT; its
files are checked against their SHA-256 before anything else. OUT_DIR gets
  body.onnx  the document encoder up to the vector of every token
  head.onnx  from some of those vectors to the highest strength of every word
  vocab.bin  the word table of the question side (vocab.py)
Both models have the weights of their matrix multiplications and lookups quantized to integers.

No code that comes with the model is run and nothing is fetched from the network. The packages of
requirements.txt must be importable.
"""

import hashlib
import json
import os
import shutil
import subprocess
import sys
import tempfile

REPOSITORY = "nlpai-lab/KURE-Sparse-nano-inference-free"
COMMIT = "e7fe091c3fa68101805959a2d4c59ef0e116f58f"

DOCUMENT = "document_0_Transformer"
POOLING = "document_1_ShiftedTopKSpladePooling"
QUERY = "query_0_CanonicalStaticEmbedding"

# Every file that changes the result.
FILES = {
    DOCUMENT + "/model.safetensors": "9f068400bccee1001224cdd5df0bec0d66026902e615684d5d08271d201af4e8",
    DOCUMENT + "/config.json": "f27c8b96117b935111898018c4158368a591730423dcf1d21100b4479b719f04",
    DOCUMENT + "/tokenizer.json": "58e7d1edd61000f576acd4fdc89ea269c44f4532b65bb42e52ef5165c1ea3c1a",
    POOLING + "/config.json": "266df613cd5daa1c9c01a27ac89b023efaf55407db6ccc6bab8763f562cc5689",
    QUERY + "/model.safetensors": "1abf5c9f7febd0b42111a13179e49e6f95c4ccd9e6b4100ac8ff42b295cefd08",
    QUERY + "/config.json": "8756bb1225642f83a998d0c3337e040ffb5829b08fc040065d4399fe41d4a8b0",
    QUERY + "/tokenizer.json": "5de97b89f9e6cd95928493504b384063a0af378c32aad46486418b965e54bd1c",
}

OUTPUTS = ("body.onnx", "head.onnx", "vocab.bin")


def check(ok, what):
    if not ok:
        sys.exit("convert.py: " + what)


def check_files(model_dir):
    for name, want in FILES.items():
        path = os.path.join(model_dir, name)
        check(os.path.isfile(path), "there is no " + path)
        digest = hashlib.sha256()
        with open(path, "rb") as f:
            for part in iter(lambda: f.read(1 << 20), b""):
                digest.update(part)
        check(digest.hexdigest() == want, "%s does not have the SHA-256 of commit %s of %s:\n  %s, not %s"
              % (path, COMMIT, REPOSITORY, digest.hexdigest(), want))


def strip(message):
    """Clears the notes the exporter leaves in every part of a model, which hold paths of this
    machine."""
    for field, value in message.ListFields():
        if field.name in ("metadata_props", "doc_string"):
            message.ClearField(field.name)
        elif field.type == field.TYPE_MESSAGE:
            for part in [value] if hasattr(value, "ListFields") else value:
                strip(part)


def clean(source, target):
    import onnx

    model = onnx.load(source)
    strip(model)
    onnx.save(model, target)


def export(model_dir, work):
    """Writes body.onnx and head.onnx with their full weights into work."""
    import torch
    from transformers import AutoModelForMaskedLM

    with open(os.path.join(model_dir, POOLING, "config.json"), encoding="utf-8") as f:
        pooling = json.load(f)
    whole = AutoModelForMaskedLM.from_pretrained(
        os.path.join(model_dir, DOCUMENT), dtype=torch.float32, local_files_only=True,
        trust_remote_code=False, attn_implementation="sdpa").eval()

    class Body(torch.nn.Module):
        def __init__(self):
            super().__init__()
            self.encoder = whole.model
            self.transform = whole.head

        def forward(self, input_ids, attention_mask):
            return self.transform(self.encoder(input_ids=input_ids, attention_mask=attention_mask).last_hidden_state)

    class Head(torch.nn.Module):
        def __init__(self):
            super().__init__()
            self.decoder = whole.decoder
            keep = torch.ones(whole.config.vocab_size)
            keep[pooling["masked_vocab_ids"]] = 0
            self.register_buffer("keep", keep)

        def forward(self, hidden):
            return (self.decoder(hidden) - pooling["logit_shift"]).relu().amax(0).log1p() * self.keep

    def save(module, inputs, shapes, input_names, output_name, file):
        torch.onnx.export(module.eval(), inputs, os.path.join(work, file), input_names=input_names,
                          output_names=[output_name], dynamic_shapes=shapes, dynamo=True, opset_version=20,
                          external_data=False)

    batch = torch.export.Dim("batch", min=1, max=64)
    length = torch.export.Dim("seq", min=4, max=8192)
    rows = torch.export.Dim("n", min=2, max=4096)
    ids = torch.randint(6, 40000, (2, 64), generator=torch.Generator().manual_seed(0))
    with torch.no_grad():
        save(Body(), (ids, torch.ones_like(ids)),
             {"input_ids": {0: batch, 1: length}, "attention_mask": {0: batch, 1: length}},
             ["input_ids", "attention_mask"], "hidden", "body.onnx")
        save(Head(), (torch.zeros(16, whole.config.hidden_size),), {"hidden": {0: rows}},
             ["hidden"], "terms", "head.onnx")


def quantize(source, target):
    from onnxruntime.quantization import QuantType, quantize_dynamic

    # 7비트 범위(reduce_range): 8비트 무게는 VNNI가 없는 x64에서 곱셈이 넘쳐 틀린 값이 나온다.
    quantize_dynamic(source, target, weight_type=QuantType.QInt8, per_channel=True, reduce_range=True,
                     op_types_to_quantize=["MatMul", "Gemm", "Gather"])


def main():
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    model_dir, out = os.path.abspath(sys.argv[1]), sys.argv[2]
    check_files(model_dir)
    os.environ["HF_HUB_OFFLINE"] = "1"
    os.environ["TRANSFORMERS_OFFLINE"] = "1"
    os.environ["HF_HUB_DISABLE_TELEMETRY"] = "1"

    os.makedirs(out, exist_ok=True)
    # An earlier result must not be taken for the result of a run that failed.
    for name in OUTPUTS:
        if os.path.exists(os.path.join(out, name)):
            os.remove(os.path.join(out, name))
    work = tempfile.mkdtemp(prefix=".convert.", dir=out)
    try:
        vocab = os.path.join(os.path.dirname(os.path.abspath(__file__)), "vocab.py")
        subprocess.run([sys.executable, "-I", vocab, os.path.join(model_dir, QUERY), os.path.join(work, "vocab.bin")],
                       check=True)
        export(model_dir, work)
        for name in ("body.onnx", "head.onnx"):
            full, small = os.path.join(work, "full-" + name), os.path.join(work, "small-" + name)
            clean(os.path.join(work, name), full)
            quantize(full, small)
            clean(small, os.path.join(work, name))
        for name in OUTPUTS:
            path = os.path.join(work, name)
            with open(path, "rb") as f:
                data = f.read()
            # The models are published: no path of this machine may be left in them.
            for private in (os.path.expanduser("~"), sys.prefix, work, model_dir):
                check(len(private) < 2 or os.fsencode(private) not in data, "%s names the path %s" % (name, private))
            os.replace(path, os.path.join(out, name))
    finally:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
