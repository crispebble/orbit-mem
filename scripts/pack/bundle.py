#!/usr/bin/env python3
"""The part of build.sh and publish.sh that reads and writes files. Standard library only.

usage: bundle.py pack --model DIR --ort DIR --bin DIR --out DIR
       bundle.py compare --catalog FILE --out DIR
       bundle.py outside --out DIR INPUT_DIR...

pack writes into OUT one archive per platform, SHA256SUMS and catalog-values.json. MODEL holds the
result of convert.py, ORT the four release files of ONNX Runtime, whose SHA-256 the caller has
checked, and BIN the encoder of every platform as <os>-<arch>/orbit-mem-encoder[.exe]. The same
input gives the same bytes (with the same version of Python and zlib).

compare checks that the four archives in OUT are those that the catalog of the program lists, their
unpacked size too where the catalog has it, and prints their paths.

outside fails when OUT is one of the input folders or lies inside one, whether or not it exists yet.
"""

import argparse
import gzip
import hashlib
import io
import json
import os
import sys
import tarfile
import zipfile

NAME = "kure-sparse-nano"
VERSION = "1"
TAG = "pack-%s-%s" % (NAME, VERSION)
DOWNLOADS = "https://github.com/crispebble/orbit-mem/releases/download/%s/" % TAG
ORT_VERSION = "1.32.0"

# The license texts of licenses/ that go into an archive. Nothing else of that folder does.
LICENSE_FILES = ("Apache-2.0.txt", "go-LICENSE.txt", "golang.org-x-sys-LICENSE.txt")

# platform: (release file of ONNX Runtime, library in it, its name in the pack)
PLATFORMS = {
    "darwin-arm64": ("osx-arm64", "tgz", "libonnxruntime.%s.dylib" % ORT_VERSION, "libonnxruntime.dylib"),
    "linux-arm64": ("linux-aarch64", "tgz", "libonnxruntime.so.%s" % ORT_VERSION, "libonnxruntime.so"),
    "linux-amd64": ("linux-x64", "tgz", "libonnxruntime.so.%s" % ORT_VERSION, "libonnxruntime.so"),
    "windows-amd64": ("win-x64", "zip", "onnxruntime.dll", "onnxruntime.dll"),
}

# pack.json without the list of files. The scores are what sparse.Query.Score gives for the example
# of the model description.
MANIFEST = {
    "protocol": 1,
    "name": NAME,
    "version": VERSION,
    "kind": "sparse",
    "model": {
        "name": "nlpai-lab/KURE-Sparse-nano-inference-free",
        "url": "https://huggingface.co/nlpai-lab/KURE-Sparse-nano-inference-free",
        "commit": "e7fe091c3fa68101805959a2d4c59ef0e116f58f",
    },
    "license": "Apache-2.0",
    "languages": ["ko", "en"],
    "maxTokens": 512,
    "scale": 3.52,
    "minMemoryMB": 8192,
    "selfCheck": {
        "query": "훈민정음은 언제 만들어졌나요?",
        "texts": [
            "세종대왕은 1443년에 훈민정음을 창제하고 1446년에 이를 반포하였다.",
            "김치는 배추나 무를 소금에 절인 뒤 고춧가루와 젓갈을 넣어 발효시킨 음식이다.",
            "한라산은 해발 1,947m로 남한에서 가장 높은 산이며 제주도 중앙에 자리한다.",
        ],
        "scores": [8.973, 3.446, 1.553],
    },
}


def check(ok, what):
    if not ok:
        sys.exit("bundle.py: " + what)


def read(path):
    check(os.path.isfile(path), "there is no " + path)
    with open(path, "rb") as f:
        return f.read()


def sha256(data):
    return hashlib.sha256(data).hexdigest()


def archive_name(platform):
    return "orbit-mem-pack-%s-%s-%s.tar.gz" % (NAME, VERSION, platform)


def runtime_files(ort_dir, platform):
    """Returns the library and the license files of ONNX Runtime, read out of its release file."""
    target, kind, library, installed = PLATFORMS[platform]
    top = "onnxruntime-%s-%s" % (target, ORT_VERSION)
    members = {
        "lib/" + installed: top + "/lib/" + library,
        "LICENSES/onnxruntime-LICENSE.txt": top + "/LICENSE",
        "LICENSES/onnxruntime-ThirdPartyNotices.txt": top + "/ThirdPartyNotices.txt",
    }
    path = os.path.join(ort_dir, "%s.%s" % (top, kind))
    # Members are read into memory and never extracted, so no name in the file reaches the disk.
    if kind == "zip":
        with zipfile.ZipFile(path) as z:
            return {name: z.read(member) for name, member in members.items()}
    files = {}
    with tarfile.open(path) as t:
        for name, member in members.items():
            info = t.getmember(member)
            check(info.isreg(), member + " is not a regular file")
            files[name] = t.extractfile(info).read()
    return files


def write_archive(path, files, executables):
    """Writes files, a dict of name to content, with pack.json first and nothing that depends on
    the machine or the time."""
    with open(path, "wb") as f, gzip.GzipFile(filename="", mode="wb", compresslevel=6, fileobj=f, mtime=0) as z:
        with tarfile.open(fileobj=z, mode="w", format=tarfile.USTAR_FORMAT) as t:
            for name in sorted(files, key=lambda n: (n != "pack.json", n)):
                info = tarfile.TarInfo(name)  # owner 0, no owner names, time 0
                info.size = len(files[name])
                info.mode = 0o755 if name in executables else 0o644
                t.addfile(info, io.BytesIO(files[name]))


def pack(model_dir, ort_dir, bin_dir, out):
    here = os.path.dirname(os.path.abspath(__file__))
    common = {name: read(os.path.join(model_dir, name)) for name in ("body.onnx", "head.onnx", "vocab.bin")}
    common["NOTICE"] = read(os.path.join(here, "NOTICE"))
    for name in LICENSE_FILES:
        common["LICENSES/" + name] = read(os.path.join(here, "licenses", name))
    # The encoder is a part of orbit-mem: the license of the repository itself.
    common["LICENSES/orbit-mem-LICENSE.txt"] = read(os.path.join(here, "..", "..", "LICENSE"))

    sums, platforms = [], {}
    for platform in sorted(PLATFORMS):
        encoder = "orbit-mem-encoder" + (".exe" if platform.startswith("windows") else "")
        files = dict(common, **runtime_files(ort_dir, platform))
        files[encoder] = read(os.path.join(bin_dir, platform, encoder))
        listed = [{"path": name, "size": len(data), "sha256": sha256(data)} for name, data in sorted(files.items())]
        manifest = dict(MANIFEST, files=listed)
        files["pack.json"] = (json.dumps(manifest, ensure_ascii=False, indent=2) + "\n").encode("utf-8")

        name = archive_name(platform)
        library = "lib/" + PLATFORMS[platform][3]
        write_archive(os.path.join(out, name), files, {encoder, library})
        data = read(os.path.join(out, name))
        sums.append("%s  %s\n" % (sha256(data), name))
        platforms[platform] = {"url": DOWNLOADS + name, "size": len(data), "sha256": sha256(data),
                               "unpacked": sum(map(len, files.values()))}

    with open(os.path.join(out, "SHA256SUMS"), "w", newline="\n") as f:
        f.write("".join(sums))
    with open(os.path.join(out, "catalog-values.json"), "w", newline="\n") as f:
        json.dump({"name": NAME, "version": VERSION, "platforms": platforms}, f, indent=2)
        f.write("\n")


def unpacked_size(data):
    with tarfile.open(fileobj=io.BytesIO(data)) as t:
        return sum(member.size for member in t)


def compare(catalog, out):
    with open(catalog, encoding="utf-8") as f:
        entries = [e for e in json.load(f)["packs"] if (e["name"], e["version"]) == (NAME, VERSION)]
    check(len(entries) == 1, "%s does not list %s %s exactly once" % (catalog, NAME, VERSION))
    listed = entries[0]["platforms"]
    check(sorted(listed) == sorted(PLATFORMS), "%s lists the platforms %s" % (catalog, ", ".join(sorted(listed))))
    paths = []
    for platform in sorted(PLATFORMS):
        name = archive_name(platform)
        path = os.path.join(out, name)
        check(os.path.isfile(path), "there is no " + path)
        data = read(path)
        want = {"url": DOWNLOADS + name, "size": len(data), "sha256": sha256(data)}
        got = {key: listed[platform].get(key) for key in want}
        check(got == want, "%s is not the archive the catalog lists for %s:\n  file    %s\n  catalog %s"
              % (path, platform, json.dumps(want), json.dumps(got)))
        if "unpacked" in listed[platform]:
            size = unpacked_size(data)
            check(listed[platform]["unpacked"] == size, "%s holds files of %d bytes, but the catalog lists unpacked %s for %s"
                  % (path, size, json.dumps(listed[platform]["unpacked"]), platform))
        paths.append(path)
    print("\n".join(paths))


def outside(out, inputs):
    path = os.path.realpath(out)
    while True:
        for folder in inputs:
            # samefile: names that differ only in case can be the same folder.
            check(not (os.path.exists(path) and os.path.exists(folder) and os.path.samefile(path, folder)),
                  "--out %s is the input folder %s or lies inside it" % (out, folder))
        if path == os.path.dirname(path):
            return
        path = os.path.dirname(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)
    for command, names in (("pack", ("model", "ort", "bin", "out")), ("compare", ("catalog", "out"))):
        sub = commands.add_parser(command)
        for name in names:
            sub.add_argument("--" + name, required=True)
    sub = commands.add_parser("outside")
    sub.add_argument("--out", required=True)
    sub.add_argument("inputs", nargs="+")
    args = vars(parser.parse_args())
    command = args.pop("command")
    if command == "pack":
        pack(args["model"], args["ort"], args["bin"], args["out"])
    elif command == "outside":
        outside(args["out"], args["inputs"])
    else:
        compare(args["catalog"], args["out"])


if __name__ == "__main__":
    main()
