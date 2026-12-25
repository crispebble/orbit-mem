#!/usr/bin/env python3
"""Write vocab.bin, the word table of a search model pack, from the files of the model.

usage: vocab.py QUERY_DIR OUT

QUERY_DIR is the question side of the model: tokenizer.json, config.json with canonical_ids and
model.safetensors with one weight per canonical id. The format of OUT is documented at
sparse.OpenVocab. Standard library only.
"""

import json
import math
import os
import struct
import sys

DOCUMENT_MARK = "[D] "


def check(ok, what):
    if not ok:
        sys.exit("vocab.py: " + what)


def read_weights(path):
    with open(path, "rb") as f:
        data = f.read()
    (size,) = struct.unpack_from("<Q", data)
    header = json.loads(data[8 : 8 + size])
    header.pop("__metadata__", None)
    check(len(header) == 1, "expected one tensor in " + path)
    (tensor,) = header.values()
    check(tensor["dtype"] == "F32" and len(tensor["shape"]) == 1, "expected a vector of F32")
    start, end = tensor["data_offsets"]
    count = tensor["shape"][0]
    check(end - start == 4 * count, "tensor size does not match its shape")
    return struct.unpack_from("<%df" % count, data, 8 + size + start)


def check_splitting(tokenizer):
    # The program splits text in its own code. A model that splits differently needs new code, not
    # only a new table.
    normalizer, model = tokenizer["normalizer"], tokenizer["model"]
    check(normalizer["type"] == "BertNormalizer", "normalizer is not BertNormalizer")
    check(normalizer["clean_text"] and normalizer["handle_chinese_chars"], "unexpected normalizer settings")
    check(not normalizer["lowercase"] and not normalizer["strip_accents"], "the normalizer changes letters")
    check(tokenizer["pre_tokenizer"]["type"] == "BertPreTokenizer", "pre-tokenizer is not BertPreTokenizer")
    check(model["type"] == "WordPiece", "model is not WordPiece")
    check(model["continuing_subword_prefix"] == "##", "unexpected prefix of a continuing piece")
    check(model["max_input_chars_per_word"] == 100, "unexpected longest word")
    for token in tokenizer["added_tokens"]:
        check(not token["lstrip"] and not token["rstrip"] and not token["single_word"], "unexpected added token")
        # The program tells the two kinds apart by the space.
        check(token["normalized"] == (" " in token["content"]), "unexpected added token " + token["content"])


def build(query_dir):
    with open(os.path.join(query_dir, "tokenizer.json"), encoding="utf-8") as f:
        tokenizer = json.load(f)
    with open(os.path.join(query_dir, "config.json"), encoding="utf-8") as f:
        canonical = json.load(f)["canonical_ids"]
    weights = read_weights(os.path.join(query_dir, "model.safetensors"))
    # A negative or missing id would silently take the weight of another word.
    check(canonical and all(type(term) is int and 0 <= term <= 0xFFFF for term in canonical), "wrong canonical_ids")
    terms = max(canonical) + 1
    check(len(weights) == terms, "%d weights for %d canonical ids" % (len(weights), terms))
    check_splitting(tokenizer)

    words = dict(tokenizer["model"]["vocab"])
    special = set()
    for token in tokenizer["added_tokens"]:
        check(words.setdefault(token["content"], token["id"]) == token["id"], "two ids for " + token["content"])
        special.add(token["id"])
    check(sorted(words.values()) == list(range(len(canonical))), "ids do not match canonical_ids")

    # Special tokens have weight 0: that is how the program knows them.
    ids = [words[name] for name in ("<cls>", "<sep>", DOCUMENT_MARK, tokenizer["model"]["unk_token"])]
    check(set(ids) <= special, "cls, sep, the document mark and unk must be added tokens")

    entries, texts, end = [], [], 0
    for text, token_id in sorted((word.encode("utf-8"), token_id) for word, token_id in words.items()):
        term = canonical[token_id]
        weight = 0.0
        if token_id not in special:
            weight = weights[term]
            check(math.isfinite(weight) and weight > 0, "weight of word %d is not positive" % token_id)
        end += len(text)
        texts.append(text)
        entries.append(struct.pack("<IHHf", end, token_id, term, weight))
    header = b"OMVOCAB1" + struct.pack("<I4H", len(entries), *ids)
    return header + b"".join(entries) + b"".join(texts)


def main():
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    out = sys.argv[2]
    data = build(sys.argv[1])
    # OUT appears only when it is complete.
    partial = out + ".partial"
    try:
        with open(partial, "wb") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.replace(partial, out)
    finally:
        if os.path.exists(partial):
            os.remove(partial)


if __name__ == "__main__":
    main()
