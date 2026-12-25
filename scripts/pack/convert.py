#!/usr/bin/env python3
"""Make the model files of the search model pack out of the files of the model.

usage: convert.py MODEL_DIR OUT_DIR

MODEL_DIR is a copy of nlpai-lab/KURE-Sparse-nano-inference-free at the commit named in COMMIT; its
files are checked against their SHA-256 before anything else. OUT_DIR gets
  body.onnx  the document encoder up to the vector of every token
  head.onnx  from some of those vectors to the highest strength of every word
  vocab.bin  the word table of the question side (vocab.py)
Both models have the weights of their matrix multiplications and lookups quantized to integers.

Before the files are put into OUT_DIR, the exported models are run on one fixed input and compared
with the model they were made from. Files of an earlier run in OUT_DIR are removed first, so that a
run that fails leaves none. OUT_DIR must not be or lie inside MODEL_DIR.

No code that comes with the model is run and nothing is fetched from the network. The packages of
requirements.txt must be importable.
"""

import builtins
import hashlib
import json
import os
import runpy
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

# The input of the comparison of the full weights: random word ids, as many as the pack reads at most.
CHECK_TOKENS = 512
CHECK_SEED = 0
# How far a value of the exported models may be from that of the model. On such inputs they differ by
# up to 0.0006 (token vectors, values up to 9) and 0.0003 (word strengths, up to 3): rounding.
HIDDEN_LIMIT = 0.01
TERMS_LIMIT = 0.005
# The quantized models are compared on the texts of the self check of the pack, where they have a
# cosine of 0.993 and more. Random ids are no measure here: they are no text, and give 0.97.
MIN_COSINE = 0.98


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


def check_loading(loading):
    """Stops when the weights of the file and those of the model are not the same ones: a missing
    weight would be made up at random."""
    wrong = {kind: sorted(map(str, names))[:5] for kind, names in loading.items() if names}
    check(not wrong, "the weights do not fit the model: %s" % wrong)


def export(model_dir, work):
    """Writes body.onnx and head.onnx with their full weights into work. Returns a function that gives
    what the model itself computes for word ids, the vectors of the tokens and the strength of every
    word, and the ids of the marks whose places the strengths leave out."""
    import torch
    from transformers import AutoModelForMaskedLM
    from transformers.models.modernbert import modeling_modernbert

    # The model goes through its two kinds of position embeddings in the order of a set, which changes
    # from one run of Python to the next, and with it the bytes of body.onnx. The order is fixed here.
    modeling_modernbert.set = lambda items: sorted(builtins.set(items), reverse=True)

    with open(os.path.join(model_dir, POOLING, "config.json"), encoding="utf-8") as f:
        pooling = json.load(f)
    whole, loading = AutoModelForMaskedLM.from_pretrained(
        os.path.join(model_dir, DOCUMENT), dtype=torch.float32, local_files_only=True,
        trust_remote_code=False, attn_implementation="sdpa", output_loading_info=True)
    check_loading(loading)
    whole.eval()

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

    # The marks that say what a text is, a stored text or a question. The model was trained to pool
    # without their places, and the encoder leaves them out.
    marks = pooling["prefix_token_ids"]

    def reference(ids):
        given = torch.from_numpy(ids)
        with torch.no_grad():
            out = whole(input_ids=given, attention_mask=torch.ones_like(given), output_hidden_states=True)
            hidden = whole.head(out.hidden_states[-1])
            # The pooling of the model, over all words at once and not over the two halves.
            keep = ~torch.isin(given[0], torch.tensor(marks))
            strengths = out.logits[0][keep] - pooling["logit_shift"]
            strengths[:, pooling["masked_vocab_ids"]] = 0
            return hidden.numpy(), strengths.relu().log1p().amax(0).numpy()

    return reference, marks


def check_inputs(model_dir):
    """Returns the word ids of the texts the quantized models are compared on, made as the encoder
    makes them."""
    import numpy
    from tokenizers import Tokenizer

    tokenizer = Tokenizer.from_file(os.path.join(model_dir, DOCUMENT, "tokenizer.json"))
    bundle = runpy.run_path(os.path.join(os.path.dirname(os.path.abspath(__file__)), "bundle.py"))
    return [numpy.array([tokenizer.encode("[D] " + text).ids], dtype=numpy.int64)
            for text in bundle["MANIFEST"]["selfCheck"]["texts"]]


def run_models(body, head, ids, marks):
    """Returns what the two exported models compute for word ids, as reference does: the head model
    does not get the rows of the marks, as in the encoder."""
    import numpy
    import onnxruntime

    def run(path, output, inputs):
        options = onnxruntime.SessionOptions()
        # ONNX Runtime의 KleidiAI 코드는 신호를 받으면 오류 없이 틀린 값을 낸다. 실행기도 끈다.
        options.add_session_config_entry("mlas.disable_kleidiai", "1")
        session = onnxruntime.InferenceSession(path, options, providers=["CPUExecutionProvider"])
        return session.run([output], inputs)[0]

    hidden = run(body, "hidden", {"input_ids": ids, "attention_mask": numpy.ones_like(ids)})
    return hidden, run(head, "terms", {"hidden": hidden[0][~numpy.isin(ids[0], marks)]})


def compare_full(want, got):
    """Stops when a model exported with its full weights does not compute what the model computes."""
    for what, a, b, limit in (("token vectors", want[0], got[0], HIDDEN_LIMIT),
                              ("word strengths", want[1], got[1], TERMS_LIMIT)):
        check(a.shape == b.shape, "the exported model gives %s of shape %s, not %s" % (what, b.shape, a.shape))
        difference = float(abs(a - b).max())
        print("convert.py: exported %s differ by at most %.2g (limit %g)" % (what, difference, limit),
              file=sys.stderr)
        # not <=: a NaN must stop too.
        check(difference <= limit, "the exported %s differ from those of the model by %.3g" % (what, difference))


def compare_quantized(want, got):
    """Stops when the quantized models, one after the other, are too far from the model."""
    norms = float(want @ want) ** 0.5 * float(got @ got) ** 0.5
    # A model that gives no word at all has no cosine.
    cosine = float(want @ got) / norms if norms > 0 else float("nan")
    print("convert.py: cosine of the quantized model with the model %.5f (at least %g)" % (cosine, MIN_COSINE),
          file=sys.stderr)
    check(cosine >= MIN_COSINE, "the quantized model has the cosine %.5f with the model" % cosine)


def quantize(source, target):
    from onnxruntime.quantization import QuantType, quantize_dynamic

    # 7비트 범위(reduce_range): 8비트 무게는 VNNI가 없는 x64에서 곱셈이 넘쳐 틀린 값이 나온다.
    quantize_dynamic(source, target, weight_type=QuantType.QInt8, per_channel=True, reduce_range=True,
                     op_types_to_quantize=["MatMul", "Gemm", "Gather"])


def build(model_dir, work):
    """Writes the three files of OUTPUTS into work and stops when the models are not those of the
    model."""
    vocab = os.path.join(os.path.dirname(os.path.abspath(__file__)), "vocab.py")
    subprocess.run([sys.executable, "-I", vocab, os.path.join(model_dir, QUERY), os.path.join(work, "vocab.bin")],
                   check=True)
    reference, marks = export(model_dir, work)
    import numpy

    ids = numpy.random.default_rng(CHECK_SEED).integers(6, 40000, (1, CHECK_TOKENS), dtype=numpy.int64)
    full = {name: os.path.join(work, "full-" + name) for name in ("body.onnx", "head.onnx")}
    small = {name: os.path.join(work, "small-" + name) for name in full}
    for name in full:
        clean(os.path.join(work, name), full[name])
    # The very files that are quantized.
    compare_full(reference(ids), run_models(full["body.onnx"], full["head.onnx"], ids, marks))
    for name in full:
        quantize(full[name], small[name])
        clean(small[name], os.path.join(work, name))
    for text in check_inputs(model_dir):
        got = run_models(os.path.join(work, "body.onnx"), os.path.join(work, "head.onnx"), text, marks)
        compare_quantized(reference(text)[1], got[1])


def publish(work, out, private):
    """Moves the files of OUTPUTS from work into out: all of them or none."""
    # All are looked at before the first one is moved.
    for name in OUTPUTS:
        with open(os.path.join(work, name), "rb") as f:
            data = f.read()
        # The models are published: no path of this machine may be left in them.
        for path in private:
            check(len(path) < 2 or os.fsencode(path) not in data, "%s names the path %s" % (name, path))
    try:
        for name in OUTPUTS:
            os.replace(os.path.join(work, name), os.path.join(out, name))
    except BaseException:
        remove_outputs(out)
        raise


def remove_outputs(out):
    for name in OUTPUTS:
        if os.path.exists(os.path.join(out, name)):
            os.remove(os.path.join(out, name))


def main():
    # An empty argument would stand for the current folder, whose files must not be removed.
    if len(sys.argv) != 3 or not all(sys.argv[1:]):
        sys.exit(__doc__)
    model_dir, out = os.path.abspath(sys.argv[1]), sys.argv[2]
    inside = os.path.realpath(out)
    while inside != os.path.dirname(inside):
        check(not (os.path.exists(inside) and os.path.exists(model_dir) and os.path.samefile(inside, model_dir)),
              "OUT_DIR %s is MODEL_DIR or lies inside it" % out)
        inside = os.path.dirname(inside)
    # An earlier result must not be taken for the result of a run that fails.
    remove_outputs(out)
    check_files(model_dir)
    os.environ["HF_HUB_OFFLINE"] = "1"
    os.environ["TRANSFORMERS_OFFLINE"] = "1"
    os.environ["HF_HUB_DISABLE_TELEMETRY"] = "1"

    os.makedirs(out, exist_ok=True)
    work = tempfile.mkdtemp(prefix=".convert.", dir=out)
    try:
        build(model_dir, work)
        publish(work, out, (os.path.expanduser("~"), sys.prefix, work, model_dir))
    finally:
        shutil.rmtree(work, ignore_errors=True)


if __name__ == "__main__":
    main()
