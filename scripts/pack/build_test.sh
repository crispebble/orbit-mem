#!/bin/sh
# build.sh, convert.py, publish.sh의 시험. 모델, ONNX Runtime, gh는 가짜다. 실행기는 한 플랫폼만 진짜로 빌드한다.
set -u
SRC=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd -P)
ROOT=$(mktemp -d "${TMPDIR:-/tmp}/orbit-pack-test.XXXXXX") || exit 1
ROOT=$(CDPATH= cd -- "${ROOT:?}" && pwd -P)
trap 'rm -rf "${ROOT:?}"' EXIT
export LC_ALL=C
FAILS=0

check() { # 이름 결과코드
	if [ "$2" -eq 0 ]; then echo "ok   - $1"; else echo "FAIL - $1"; FAILS=$((FAILS + 1)); fi
}

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid

REPO="${ROOT:?}/repo"
mkdir -p "$REPO/scripts" "$ROOT/fakebin" "$ROOT/ort" "$ROOT/model" "$ROOT/query" "$REPO/packcheck"
cp -R "$SRC/go.mod" "$SRC/go.sum" "$SRC/cmd" "$SRC/internal" "$SRC/.gitignore" "$REPO/"
cp -R "$SRC/scripts/pack" "$REPO/scripts/pack"
# 저장소에는 파이썬이 남긴 것이 없어야 publish.sh의 깨끗한 작업 트리를 흉내 낼 수 있다.
export PYTHONDONTWRITEBYTECODE=1

# 가짜 ONNX Runtime 배포 파일: 진짜처럼 링크와 쓰지 않는 파일이 함께 있다.
python3 -I - "$ROOT/ort" <<'PY' || exit 1
import io, sys, tarfile, zipfile
out = sys.argv[1]
def tgz(name, lib, link):
    with tarfile.open("%s/%s.tgz" % (out, name), "w:gz") as t:
        for path, data in (("LICENSE", b"MIT " + name.encode()), ("ThirdPartyNotices.txt", b"notices " + name.encode()),
                           ("lib/" + lib, b"library of " + name.encode()), ("lib/unused", b"unused")):
            i = tarfile.TarInfo(name + "/" + path)
            i.size = len(data)
            t.addfile(i, io.BytesIO(data))
        i = tarfile.TarInfo(name + "/lib/" + link)
        i.type, i.linkname = tarfile.SYMTYPE, lib
        t.addfile(i)
tgz("onnxruntime-osx-arm64-1.32.0", "libonnxruntime.1.32.0.dylib", "libonnxruntime.1.dylib")
tgz("onnxruntime-linux-aarch64-1.32.0", "libonnxruntime.so.1.32.0", "libonnxruntime.so")
tgz("onnxruntime-linux-x64-1.32.0", "libonnxruntime.so.1.32.0", "libonnxruntime.so")
name = "onnxruntime-win-x64-1.32.0"
with zipfile.ZipFile("%s/%s.zip" % (out, name), "w") as z:
    for path, data in (("LICENSE", "MIT "), ("ThirdPartyNotices.txt", "notices "), ("lib/onnxruntime.dll", "library of ")):
        z.writestr(name + "/" + path, data + name)
PY
(cd "$ROOT/ort" && shasum -a 256 onnxruntime-*) > "$REPO/scripts/pack/ort.sha256"

# 작은 단어표: vocab.py가 만든 것을 그대로 묶는다.
python3 -I - "$ROOT/query" <<'PY' || exit 1
import json, struct, sys
d = sys.argv[1]
words = ["<unk>", "<cls>", "<sep>", "[D] ", "[Q] ", "a", "b", "##b"]
canon = [0, 1, 2, 3, 4, 5, 6, 6]
added = [{"id": i, "content": w, "lstrip": False, "rstrip": False, "single_word": False, "normalized": " " in w}
         for i, w in enumerate(words[:5])]
tok = {"added_tokens": added,
       "normalizer": {"type": "BertNormalizer", "clean_text": True, "handle_chinese_chars": True,
                      "strip_accents": False, "lowercase": False},
       "pre_tokenizer": {"type": "BertPreTokenizer"},
       "model": {"type": "WordPiece", "unk_token": "<unk>", "continuing_subword_prefix": "##",
                 "max_input_chars_per_word": 100,
                 "vocab": {w: i for i, w in enumerate(words) if i not in (3, 4)}}}
json.dump(tok, open(d + "/tokenizer.json", "w"))
json.dump({"canonical_ids": canon}, open(d + "/config.json", "w"))
data = struct.pack("<7f", 0, 0, 0, 0, 0, 1.5, 2.5)
head = json.dumps({"weight": {"dtype": "F32", "shape": [7], "data_offsets": [0, len(data)]}}).encode()
open(d + "/model.safetensors", "wb").write(struct.pack("<Q", len(head)) + head + data)
PY
python3 -I "$REPO/scripts/pack/vocab.py" "$ROOT/query" "$ROOT/model/vocab.bin"
check "vocab.py가 가짜 tokenizer.json으로 단어표를 만든다" $?
printf 'body model' > "$ROOT/model/body.onnx"
printf 'head model' > "$ROOT/model/head.onnx"

# 가짜 go: 진짜로 빌드할 플랫폼만 진짜 go에 넘기고, 받은 인자와 환경을 적는다.
REAL_GO=$(command -v go) || exit 1
HOST="$("$REAL_GO" env GOHOSTOS)-$("$REAL_GO" env GOHOSTARCH)"
case "$HOST" in darwin-arm64 | linux-arm64 | linux-amd64) ;; *) HOST=linux-amd64 ;; esac
cat > "$ROOT/fakebin/go" <<EOF2
#!/bin/sh
echo "\$GOOS-\$GOARCH CGO_ENABLED=\$CGO_ENABLED \$*" >> "$ROOT/go.log"
if [ "\$GOOS-\$GOARCH" = "$HOST" ]; then exec "$REAL_GO" "\$@"; fi
while [ \$# -gt 0 ]; do [ "\$1" = -o ] && out=\$2; shift; done
mkdir -p "\$(dirname "\$out")" && echo "encoder of \$GOOS-\$GOARCH" > "\$out"
EOF2
chmod +x "$ROOT/fakebin/go"

build() { # out [ort]
	GO="$ROOT/fakebin/go" bash "$REPO/scripts/pack/build.sh" --model "$ROOT/model" --ort "${2:-$ROOT/ort}" --out "$1" > "$ROOT/out" 2>&1
}
PREFIX=orbit-mem-pack-kure-sparse-nano-1
OUT="${ROOT:?}/dist"

build "$OUT"; rc=$?
[ "$rc" -eq 0 ] || cat "$ROOT/out"
check "build.sh 종료 코드 0" "$rc"
[ "$(ls -A "$OUT" 2>/dev/null)" = "SHA256SUMS
catalog-values.json
$PREFIX-darwin-arm64.tar.gz
$PREFIX-linux-amd64.tar.gz
$PREFIX-linux-arm64.tar.gz
$PREFIX-windows-amd64.tar.gz" ]; check "네 묶음, SHA256SUMS, 목록 값만 남는다" $?
(cd "$OUT" && shasum -a 256 -c SHA256SUMS >/dev/null 2>&1) && [ "$(grep -c . "$OUT/SHA256SUMS")" -eq 4 ]
check "SHA256SUMS가 네 묶음과 맞다" $?
[ "$(grep -c 'CGO_ENABLED=0 build -trimpath -buildvcs=false -o ' "$ROOT/go.log")" -eq 4 ]
check "네 플랫폼을 CGO_ENABLED=0 -trimpath -buildvcs=false로 빌드한다" $?

python3 -I - "$OUT" "$ROOT/x" "$HOST" <<'PY'
import hashlib, json, os, sys, tarfile
out, x, host = sys.argv[1:]
prefix = "orbit-mem-pack-kure-sparse-nano-1"
base = "https://github.com/crispebble/orbit-mem/releases/download/pack-kure-sparse-nano-1/"
values = json.load(open(out + "/catalog-values.json"))
assert (values["name"], values["version"]) == ("kure-sparse-nano", "1"), values
libs = {"darwin-arm64": ("libonnxruntime.dylib", "osx-arm64"), "linux-arm64": ("libonnxruntime.so", "linux-aarch64"),
        "linux-amd64": ("libonnxruntime.so", "linux-x64"), "windows-amd64": ("onnxruntime.dll", "win-x64")}
assert sorted(values["platforms"]) == sorted(libs), values
for platform, (lib, ort) in libs.items():
    name = "%s-%s.tar.gz" % (prefix, platform)
    raw = open(out + "/" + name, "rb").read()
    got = values["platforms"][platform]
    assert got == {"url": base + name, "size": len(raw), "sha256": hashlib.sha256(raw).hexdigest()}, got
    # gzip 머리글: 파일 이름이 없고 시각이 0이다.
    assert raw[3] == 0 and raw[4:8] == bytes(4), raw[:10]
    exe = "orbit-mem-encoder" + (".exe" if platform.startswith("windows") else "")
    want = ["pack.json", "LICENSES/Apache-2.0.txt", "LICENSES/go-LICENSE.txt", "LICENSES/golang.org-x-sys-LICENSE.txt",
            "LICENSES/onnxruntime-LICENSE.txt", "LICENSES/onnxruntime-ThirdPartyNotices.txt", "NOTICE", "body.onnx",
            "head.onnx", "lib/" + lib, exe, "vocab.bin"]
    dest = "%s/%s" % (x, platform)
    with tarfile.open(out + "/" + name) as t:
        members = t.getmembers()
        assert [m.name for m in members] == ["pack.json"] + sorted(want[1:]), [m.name for m in members]
        for m in members:
            mode = 0o755 if m.name in (exe, "lib/" + lib) else 0o644
            assert m.isreg() and m.mode == mode and (m.uid, m.gid, m.mtime, m.uname, m.gname) == (0, 0, 0, "", ""), \
                (platform, m.name, m.type, oct(m.mode), m.uid, m.mtime, m.uname)
            path = dest + "/" + m.name
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "wb") as f:
                f.write(t.extractfile(m).read())
            os.chmod(path, m.mode)
    read = lambda p: open(dest + "/" + p, "rb").read()
    full = "onnxruntime-%s-1.32.0" % ort
    assert read("lib/" + lib) == b"library of " + full.encode(), platform
    assert read("LICENSES/onnxruntime-LICENSE.txt") == b"MIT " + full.encode(), platform
    assert read("LICENSES/onnxruntime-ThirdPartyNotices.txt").startswith(b"notices "), platform
    if platform != host:
        assert read(exe) == ("encoder of %s\n" % platform).encode(), platform
    assert b"Apache License" in read("LICENSES/Apache-2.0.txt")
    for part in ("go-LICENSE.txt", "golang.org-x-sys-LICENSE.txt"):
        assert b"The Go Authors" in read("LICENSES/" + part)
    notice = read("NOTICE").decode()
    for word in ("nlpai-lab/KURE-Sparse-nano-inference-free", "e7fe091c3fa68101805959a2d4c59ef0e116f58f", "Apache",
                 "ONNX Runtime 1.32.0", "purego", "golang.org/x/sys", "Youngjoon", "modified", "vocab.bin"):
        assert word in notice, word
    m = json.loads(read("pack.json"))
    assert (m["protocol"], m["name"], m["version"], m["kind"]) == (1, "kure-sparse-nano", "1", "sparse"), m
    assert (m["maxTokens"], m["scale"], m["minMemoryMB"], m["languages"], m["license"]) == \
        (512, 3.52, 8192, ["ko", "en"], "Apache-2.0"), m
    assert m["model"]["commit"] == "e7fe091c3fa68101805959a2d4c59ef0e116f58f", m
    assert sorted(f["path"] for f in m["files"]) == sorted(want[1:]), m["files"]
    assert m["selfCheck"]["query"] == "훈민정음은 언제 만들어졌나요?" and m["selfCheck"]["scores"] == [8.973, 3.446, 1.553]
    assert [t[:4] for t in m["selfCheck"]["texts"]] == ["세종대왕", "김치는 ", "한라산은"]
PY
check "묶음의 목록, 권한, 시각, pack.json, 고지, 목록 값" $?

cat > "$REPO/packcheck/main.go" <<'EOF2'
package main

import (
	"log"
	"os"
	"path/filepath"

	"github.com/crispebble/orbit-mem/internal/pack/manifest"
	"github.com/crispebble/orbit-mem/internal/sparse"
)

func main() {
	for _, dir := range os.Args[1:] {
		m, err := manifest.Read(dir)
		if err != nil {
			log.Fatal(err)
		}
		if err := m.Verify(dir); err != nil {
			log.Fatal(err)
		}
		table, err := os.ReadFile(filepath.Join(dir, manifest.VocabFile))
		if err != nil {
			log.Fatal(err)
		}
		v, err := sparse.OpenVocab(table)
		if err != nil {
			log.Fatal(err)
		}
		if ids := v.Document("a bb", 16); len(ids) != 6 {
			log.Fatal("ids ", ids)
		}
	}
}
EOF2
(cd "$REPO" && "$REAL_GO" run ./packcheck "$ROOT/x/darwin-arm64" "$ROOT/x/linux-arm64" "$ROOT/x/linux-amd64" "$ROOT/x/windows-amd64")
check "manifest.Read와 Verify를 통과하고 sparse.OpenVocab이 단어표를 연다" $?
"$ROOT/x/$HOST/orbit-mem-encoder" 2>&1 | grep -q -- '--pack'
check "진짜로 빌드한 실행기($HOST)가 뜬다" $?

# 고지가 다루는 모듈이 실행기에 들어가는 바깥 모듈 전부다. 늘면 NOTICE와 LICENSES에 더해야 한다.
mods=$(for p in darwin/arm64 linux/arm64 linux/amd64 windows/amd64; do
	(cd "$SRC" && GOOS=${p%/*} GOARCH=${p#*/} CGO_ENABLED=0 "$REAL_GO" list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}}{{end}}{{end}}' ./cmd/orbit-mem-encoder) || echo FAILED
done | sort -u)
[ "$mods" = "github.com/ebitengine/purego
golang.org/x/sys" ]; check "실행기의 바깥 모듈은 고지에 적은 둘뿐이다" $?

# 같은 입력이면 같은 묶음: 입력의 시각과 권한이 달라도.
touch -t 200001010000 "$ROOT/model/"* "$ROOT/ort/"*
chmod 600 "$ROOT/model/"*
(umask 077 && build "$ROOT/dist2"); check "두 번째 빌드" $?
cmp -s "$OUT/SHA256SUMS" "$ROOT/dist2/SHA256SUMS"; check "같은 입력이면 같은 묶음" $?

# ONNX Runtime 파일의 해시가 다르면 빌드 전에 멈춘다.
cp -R "$ROOT/ort" "$ROOT/badort"; printf x >> "$ROOT/badort/onnxruntime-linux-x64-1.32.0.tgz"
: > "$ROOT/go.log"
build "$ROOT/dist3" "$ROOT/badort"; rc=$?
[ "$rc" -ne 0 ] && grep -q linux-x64 "$ROOT/out" && [ ! -s "$ROOT/go.log" ] && [ -z "$(ls -A "$ROOT/dist3" 2>/dev/null)" ]
check "ONNX Runtime의 해시가 다르면 멈춘다" $?
# 도중에 실패하면 옛 묶음이 새것과 섞이지 않는다.
mv "$ROOT/model/head.onnx" "$ROOT/head.keep"
build "$ROOT/dist2"; rc=$?
[ "$rc" -ne 0 ] && [ -z "$(ls -A "$ROOT/dist2")" ]; check "모델 파일이 없으면 멈추고 옛 묶음을 남기지 않는다" $?
mv "$ROOT/head.keep" "$ROOT/model/head.onnx"

# convert.py: 원본의 해시가 다르면 변환 도구를 읽기도 전에 멈춘다.
mkdir -p "$ROOT/src/document_0_Transformer" "$ROOT/src/document_1_ShiftedTopKSpladePooling" "$ROOT/src/query_0_CanonicalStaticEmbedding"
for f in document_0_Transformer/model.safetensors document_0_Transformer/config.json document_0_Transformer/tokenizer.json \
	document_1_ShiftedTopKSpladePooling/config.json query_0_CanonicalStaticEmbedding/model.safetensors \
	query_0_CanonicalStaticEmbedding/config.json query_0_CanonicalStaticEmbedding/tokenizer.json; do
	echo wrong > "$ROOT/src/$f"
done
python3 -I "$REPO/scripts/pack/convert.py" "$ROOT/src" "$ROOT/converted" > "$ROOT/out" 2>&1; rc=$?
[ "$rc" -ne 0 ] && grep -q 'SHA-256' "$ROOT/out" && grep -q 'model.safetensors' "$ROOT/out" && [ ! -e "$ROOT/converted" ]
check "convert.py는 해시가 다른 원본에서 멈춘다" $?

# publish.sh: 진짜 git과 가짜 gh.
cat > "$ROOT/fakebin/gh" <<EOF2
#!/bin/sh
if [ "\$1 \$2" = "release view" ]; then [ -e "$ROOT/release-exists" ]; exit; fi
for a in "\$@"; do printf '%s\n' "\$a"; done >> "$ROOT/gh.log"
EOF2
chmod +x "$ROOT/fakebin/gh"
git init -q --bare "$ROOT/origin.git"
mv "$REPO/packcheck" "$ROOT/packcheck"
mkdir -p "$REPO/internal/pack"
python3 -I - "$OUT/catalog-values.json" "$REPO/internal/pack/catalog.json" <<'PY'
import json, sys
v = json.load(open(sys.argv[1]))
other = {"name": "other", "version": "1", "platforms": {}}
json.dump({"packs": [other, dict(v, scoreRule=1, keyword=4, sure=10.17, candidate=8.14)]}, open(sys.argv[2], "w"), indent=2)
PY
(cd "$REPO" && git init -q -b main && git add -- . && git commit -qm init && git remote add origin "$ROOT/origin.git" && git push -q origin main) || exit 1

publish() {
	: > "$ROOT/gh.log"
	PATH="$ROOT/fakebin:$PATH" bash "$REPO/scripts/pack/publish.sh" --out "$OUT" "$@" > "$ROOT/out" 2>&1
}
refused() { # 이름 출력에-있어야-할-말 [publish 인자]
	name=$1 word=$2; shift 2
	publish "$@"; rc=$?
	[ "$rc" -ne 0 ] && grep -q -- "$word" "$ROOT/out" && [ ! -s "$ROOT/gh.log" ]
	r=$?
	[ "$r" -eq 0 ] || cat "$ROOT/out"
	check "$name" "$r"
}

publish --dry-run; rc=$?
[ "$rc" -eq 0 ] || cat "$ROOT/out"
[ "$rc" -eq 0 ] && [ ! -s "$ROOT/gh.log" ] && grep -q 'gh release create pack-kure-sparse-nano-1' "$ROOT/out" && grep -q -- '--latest=false' "$ROOT/out"
check "--dry-run은 할 일만 보이고 올리지 않는다" $?
publish; rc=$?
[ "$rc" -eq 0 ] || cat "$ROOT/out"
check "publish.sh 종료 코드 0" "$rc"
head=$(git -C "$REPO" rev-parse HEAD)
# 릴리스 글은 여러 줄이라 빼고 견준다.
[ "$(awk -v dist="$OUT/" 'index($0, dist) == 1 { notes = 0 } !notes { print } $0 == "--notes" { notes = 1 }' "$ROOT/gh.log")" = "release
create
pack-kure-sparse-nano-1
--repo
crispebble/orbit-mem
--target
$head
--latest=false
--title
orbit-mem search model pack kure-sparse-nano 1
--notes
$OUT/$PREFIX-darwin-arm64.tar.gz
$OUT/$PREFIX-linux-amd64.tar.gz
$OUT/$PREFIX-linux-arm64.tar.gz
$OUT/$PREFIX-windows-amd64.tar.gz" ]; check "발행 인자: 태그, 대상 커밋, --latest=false, 파일 넷" $?
grep -q 'nlpai-lab/KURE-Sparse-nano-inference-free' "$ROOT/gh.log"; check "릴리스 글에 원본 모델을 적는다" $?

arm="${OUT:?}/${PREFIX:?}-linux-arm64.tar.gz"
cp "$arm" "$ROOT/keep.tgz"
printf x >> "$arm"
refused "묶음의 해시가 목록과 다르면 올리지 않는다" linux-arm64
refused "--dry-run도 해시가 다르면 실패한다" linux-arm64 --dry-run
mv "$arm" "$ROOT/moved.tgz"
refused "묶음이 하나 없으면 올리지 않는다" linux-arm64
cp "$ROOT/keep.tgz" "$arm"

echo dirty > "$REPO/untracked"
refused "작업 트리가 깨끗하지 않으면 멈춘다" "clean"
mv "$REPO/untracked" "$ROOT/untracked"
(cd "$REPO" && git commit -q --allow-empty -m ahead)
refused "HEAD가 origin/main 끝이 아니면 멈춘다" "origin/main"
(cd "$REPO" && git push -q origin main)
git -C "$REPO" tag pack-kure-sparse-nano-1
refused "로컬에 같은 태그가 있으면 멈춘다" "already exists"
git -C "$REPO" push -q origin pack-kure-sparse-nano-1
git -C "$REPO" tag -d pack-kure-sparse-nano-1 >/dev/null
refused "원격에 같은 태그가 있으면 멈춘다" "already exists"
git -C "$REPO" push -q origin :refs/tags/pack-kure-sparse-nano-1
: > "$ROOT/release-exists"
refused "같은 태그의 릴리스(초안)가 있으면 멈춘다" "already exists"

if [ "$FAILS" -ne 0 ]; then echo "$FAILS failed"; exit 1; fi
echo "all passed"
