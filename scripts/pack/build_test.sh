#!/bin/sh
# build.sh, convert.py, publish.sh의 시험. 모델, ONNX Runtime, gh는 가짜다. 실행기는 한 플랫폼만 진짜로 빌드한다.
set -u
SRC=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd -P)
ROOT=$(mktemp -d "${TMPDIR:-/tmp}/orbit-pack-test.XXXXXX") || exit 1
ROOT=$(CDPATH= cd -- "${ROOT:?}" && pwd -P)
# go가 만드는 모듈 폴더는 읽기 전용이라 쓰기 권한을 돌려 놓고 지운다.
trap 'chmod -R u+w "${ROOT:?}"; rm -rf "${ROOT:?}"' EXIT
# 시험은 어떤 경우에도 모듈을 내려받지 않는다. build.sh가 스스로 주는 off와 구별되게 닿지 않는 주소를 둔다.
export GOPROXY=http://127.0.0.1:9
export LC_ALL=C
FAILS=0

check() { # 이름 결과코드
	if [ "$2" -eq 0 ]; then echo "ok   - $1"; else echo "FAIL - $1"; FAILS=$((FAILS + 1)); fi
}

export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_SYSTEM=/dev/null
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid

REPO="${ROOT:?}/repo"
mkdir -p "$REPO/scripts" "$ROOT/fakebin" "$ROOT/ort" "$ROOT/model" "$ROOT/query" "$REPO/packcheck"
cp -R "$SRC/LICENSE" "$SRC/go.mod" "$SRC/go.sum" "$SRC/cmd" "$SRC/internal" "$SRC/.gitignore" "$REPO/"
cp -R "$SRC/scripts/pack" "$REPO/scripts/pack"
# 저장소에는 파이썬이 남긴 것이 없어야 publish.sh의 깨끗한 작업 트리를 흉내 낼 수 있다.
export PYTHONDONTWRITEBYTECODE=1
echo finder > "$REPO/scripts/pack/licenses/.DS_Store"
echo stray > "$REPO/scripts/pack/licenses/notes.txt"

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
if [ "\$1" = env ]; then exec "$REAL_GO" "\$@"; fi
echo "\$GOOS-\$GOARCH CGO_ENABLED=\$CGO_ENABLED \$*" >> "$ROOT/go.log"
echo "GOENV=\$GOENV GOPROXY=\$GOPROXY GOFLAGS=\$GOFLAGS GOEXPERIMENT=\$GOEXPERIMENT" >> "$ROOT/goenv.log"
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
[ "$(grep -c '^GOENV=off GOPROXY=off GOFLAGS= GOEXPERIMENT=$' "$ROOT/goenv.log")" -eq 4 ]
check "go env -w의 값을 쓰지 않고 모듈을 내려받지 않는다" $?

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
    with tarfile.open(out + "/" + name) as t:
        unpacked = sum(len(t.extractfile(m).read()) for m in t)
    assert got == {"url": base + name, "size": len(raw), "sha256": hashlib.sha256(raw).hexdigest(), "unpacked": unpacked}, got
    # gzip 머리글: 파일 이름이 없고 시각이 0이다.
    assert raw[3] == 0 and raw[4:8] == bytes(4), raw[:10]
    exe = "orbit-mem-encoder" + (".exe" if platform.startswith("windows") else "")
    want = ["pack.json", "LICENSES/Apache-2.0.txt", "LICENSES/go-LICENSE.txt", "LICENSES/golang.org-x-sys-LICENSE.txt",
            "LICENSES/onnxruntime-LICENSE.txt", "LICENSES/onnxruntime-ThirdPartyNotices.txt", "LICENSES/orbit-mem-LICENSE.txt", "NOTICE", "body.onnx",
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
    assert b"Copyright (c) 2026 onidot" in read("LICENSES/orbit-mem-LICENSE.txt")
    notice = read("NOTICE").decode()
    assert "LICENSES/orbit-mem-LICENSE.txt" in notice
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

# 실패한 실행은 어느 단계에서 멈췄든 옛 결과를 남기지 않는다.
stale() { # 폴더: 앞선 실행의 결과를 흉내 낸다
	mkdir -p "$1" && for f in SHA256SUMS catalog-values.json "$PREFIX-linux-arm64.tar.gz" keep.me; do echo old > "$1/$f"; done
}
only_kept() { [ "$(ls -A "$1")" = keep.me ]; }
fails_clean() { # 이름 출력에-있어야-할-말 [ort] [model]
	stale "$ROOT/stale"
	: > "$ROOT/go.log"
	GO="$ROOT/fakebin/go" bash "$REPO/scripts/pack/build.sh" --model "${4:-$ROOT/model}" --ort "${3:-$ROOT/ort}" --out "$ROOT/stale" > "$ROOT/out" 2>&1
	rc=$?
	[ "$rc" -ne 0 ] && grep -q -- "$2" "$ROOT/out" && only_kept "$ROOT/stale"
	r=$?
	[ "$r" -eq 0 ] || cat "$ROOT/out"
	check "$1" "$r"
}
cp -R "$ROOT/ort" "$ROOT/badort"; printf x >> "$ROOT/badort/onnxruntime-linux-x64-1.32.0.tgz"
fails_clean "ONNX Runtime의 해시가 다르면 멈춘다" linux-x64 "$ROOT/badort"
[ ! -s "$ROOT/go.log" ]; check "해시가 다르면 빌드 전에 멈춘다" $?
fails_clean "모델 폴더가 없으면 멈춘다" nowhere "$ROOT/ort" "$ROOT/nowhere"
mv "$ROOT/model/head.onnx" "$ROOT/head.keep"
fails_clean "모델 파일이 없으면 멈춘다" head.onnx
mv "$ROOT/head.keep" "$ROOT/model/head.onnx"
SUMS="$REPO/scripts/pack/ort.sha256"
cp "$SUMS" "$ROOT/sums.keep"
grep -v win-x64 "$ROOT/sums.keep" > "$SUMS"
fails_clean "ort.sha256에 읽을 파일이 빠지면 멈춘다" win-x64
cp "$ROOT/sums.keep" "$SUMS"; echo "not a checksum line" >> "$SUMS"
fails_clean "ort.sha256의 깨진 줄에서 멈춘다" ort.sha256
cp "$ROOT/sums.keep" "$SUMS"
mv "$REPO/scripts/pack/licenses/go-LICENSE.txt" "$ROOT/go-license.keep"
fails_clean "고지 파일이 하나라도 없으면 멈춘다" go-LICENSE.txt
mv "$ROOT/go-license.keep" "$REPO/scripts/pack/licenses/go-LICENSE.txt"
mkdir -p "$ROOT/emptymod"
(export GOMODCACHE="$ROOT/emptymod"; fails_clean "모듈 캐시가 없으면 까닭을 말하고 멈춘다" "go mod download"; exit "$FAILS") || FAILS=$?

# 결과 폴더가 입력 폴더이거나 그 안이면 아무것도 지우기 전에 멈춘다.
inside() { # 이름 out
	stale "$2"
	build "$2"; rc=$?
	[ "$rc" -ne 0 ] && grep -q -- '--out' "$ROOT/out" && [ -e "$2/SHA256SUMS" ] && [ -e "$2/$PREFIX-linux-arm64.tar.gz" ]
	r=$?
	[ "$r" -eq 0 ] || cat "$ROOT/out"
	check "$1" "$r"
}
cp -R "$ROOT/model" "$ROOT/model.in"; cp -R "$ROOT/ort" "$ROOT/ort.in"
inside "--out이 모델 폴더면 지우기 전에 멈춘다" "$ROOT/model"
inside "--out이 모델 폴더 안이면 멈춘다" "$ROOT/model/a/b"
inside "--out이 ONNX Runtime 폴더 안이면 멈춘다" "$ROOT/ort/a"
mv "$ROOT/model" "$ROOT/model.used"; mv "$ROOT/model.in" "$ROOT/model"
mv "$ROOT/ort" "$ROOT/ort.used"; mv "$ROOT/ort.in" "$ROOT/ort"

# convert.py: 원본의 해시가 다르면 변환 도구를 읽기도 전에 멈춘다.
mkdir -p "$ROOT/src/document_0_Transformer" "$ROOT/src/document_1_ShiftedTopKSpladePooling" "$ROOT/src/query_0_CanonicalStaticEmbedding"
for f in document_0_Transformer/model.safetensors document_0_Transformer/config.json document_0_Transformer/tokenizer.json \
	document_1_ShiftedTopKSpladePooling/config.json query_0_CanonicalStaticEmbedding/model.safetensors \
	query_0_CanonicalStaticEmbedding/config.json query_0_CanonicalStaticEmbedding/tokenizer.json; do
	echo wrong > "$ROOT/src/$f"
done
convert() { python3 -I "$REPO/scripts/pack/convert.py" "$ROOT/src" "$1" > "$ROOT/out" 2>&1; }
convert "$ROOT/converted"; rc=$?
[ "$rc" -ne 0 ] && grep -q 'SHA-256' "$ROOT/out" && grep -q 'model.safetensors' "$ROOT/out" && [ ! -e "$ROOT/converted" ]
check "convert.py는 해시가 다른 원본에서 멈춘다" $?
mkdir -p "$ROOT/converted"; for f in body.onnx head.onnx vocab.bin keep.me; do echo old > "$ROOT/converted/$f"; done
convert "$ROOT/converted"; rc=$?
[ "$rc" -ne 0 ] && only_kept "$ROOT/converted"; check "convert.py는 실패하면 옛 결과를 남기지 않는다" $?
echo old > "$ROOT/src/vocab.bin"
convert "$ROOT/src"; rc=$?
[ "$rc" -ne 0 ] && grep -q 'OUT_DIR' "$ROOT/out" && [ -e "$ROOT/src/vocab.bin" ]; check "convert.py는 원본 폴더에 쓰지 않는다" $?

# 빈 인자는 현재 폴더를 뜻하지 않는다: 아무것도 지우지 않고 usage로 멈춘다.
mkdir -p "$ROOT/cwd"; for f in body.onnx head.onnx vocab.bin; do echo old > "$ROOT/cwd/$f"; done
empty_arg() { # 이름 MODEL_DIR OUT_DIR
	(cd "$ROOT/cwd" && python3 -I "$REPO/scripts/pack/convert.py" "$2" "$3") > "$ROOT/out" 2>&1; rc=$?
	[ "$rc" -ne 0 ] && grep -q 'usage:' "$ROOT/out" && [ "$(ls -A "$ROOT/cwd")" = "body.onnx
head.onnx
vocab.bin" ]
	check "$1" $?
}
empty_arg "convert.py는 빈 OUT_DIR에서 아무것도 지우지 않는다" "$ROOT/nowhere" ""
empty_arg "convert.py는 빈 MODEL_DIR에서 아무것도 지우지 않는다" "" .

# 변환을 가짜로 바꿔 결과를 옮기는 부분과 검사들을 torch 없이 본다.
cat > "$ROOT/fake_convert.py" <<'EOF2'
import contextlib, io, os, sys
sys.dont_write_bytecode = True
sys.path.insert(0, sys.argv[1])
import convert

case, root = sys.argv[2], sys.argv[3]
out = os.path.join(root, "fake-" + case)


def fake_build(model_dir, work):
    for name in convert.OUTPUTS:
        data = b"model " + name.encode()
        if case == "leak" and name == convert.OUTPUTS[-1]:
            data += os.fsencode(model_dir)
        with open(os.path.join(work, name), "wb") as f:
            f.write(data)


def run():
    convert.check_files = lambda model_dir: None
    convert.build = fake_build
    if case == "move-fails":
        real, moved = os.replace, []

        def replace(source, target):
            if moved:
                raise OSError("disk full")
            moved.append(target)
            real(source, target)
        os.replace = replace
    sys.argv = ["convert.py", os.path.join(root, "src"), out]
    try:
        convert.main()
    except (SystemExit, OSError) as stopped:
        return str(stopped)
    return ""


class Vec(list):
    """The little of a numpy array that the checks use."""
    shape = property(lambda self: (len(self),))
    __sub__ = lambda self, other: Vec(a - b for a, b in zip(self, other))
    __abs__ = lambda self: Vec(map(abs, self))
    __matmul__ = lambda self, other: sum(a * b for a, b in zip(self, other))
    max = lambda self: max(self)


def stops(check, *args):
    try:
        with contextlib.redirect_stderr(io.StringIO()):
            check(*args)
    except SystemExit as stopped:
        return str(stopped)
    return ""


left = lambda: sorted(os.listdir(out))
if case == "ok":
    assert run() == "" and left() == sorted(convert.OUTPUTS), left()
elif case == "leak":
    message = run()
    assert "names the path" in message and left() == [], (message, left())
elif case == "move-fails":
    message = run()
    assert "disk full" in message and left() == [], (message, left())
elif case == "checks":
    fine = {"missing_keys": set(), "unexpected_keys": set(), "mismatched_keys": set(), "error_msgs": []}
    assert stops(convert.check_loading, fine) == ""
    for kind in ("missing_keys", "unexpected_keys", "mismatched_keys"):
        assert "decoder.bias" in stops(convert.check_loading, dict(fine, **{kind: {"decoder.bias"}})), kind
    a, b = Vec([1.0, 2.0]), Vec([1.0, 2.5])
    assert stops(convert.compare_full, (a, a), (a, a)) == ""
    assert "token vectors" in stops(convert.compare_full, (a, a), (b, a))
    assert "word strengths" in stops(convert.compare_full, (a, a), (a, b))
    assert "word strengths" in stops(convert.compare_full, (a, a), (a, Vec([float("nan"), 2.0])))
    assert "shape" in stops(convert.compare_full, (a, a), (a, Vec([1.0])))
    assert stops(convert.compare_quantized, a, a) == ""
    assert "cosine" in stops(convert.compare_quantized, a, Vec([2.0, 1.0]))
    assert "cosine" in stops(convert.compare_quantized, a, Vec([0.0, 0.0]))
EOF2
fake() { python3 -I "$ROOT/fake_convert.py" "$REPO/scripts/pack" "$1" "$ROOT" > "$ROOT/out" 2>&1; r=$?; [ "$r" -eq 0 ] || cat "$ROOT/out"; check "$2" "$r"; }
fake ok "convert.py는 세 파일을 OUT_DIR에 둔다"
fake leak "뒤 파일이 경로 검사에 걸리면 앞 파일도 남기지 않는다"
fake move-fails "옮기다 실패하면 옮긴 것도 지운다"
fake checks "빠진 가중치와 원본과의 차이에서 멈춘다"

# publish.sh: 진짜 git과 가짜 gh.
cat > "$ROOT/fakebin/gh" <<EOF2
#!/bin/sh
if [ "\$1 \$2" = "release view" ]; then
	if [ -e "$ROOT/gh-unauthorized" ]; then echo "HTTP 401: Bad credentials" >&2; exit 1; fi
	if [ -e "$ROOT/release-exists" ]; then exit 0; fi
	echo "release not found" >&2; exit 1
fi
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

CATALOG="$REPO/internal/pack/catalog.json"
compare() { python3 -I "$REPO/scripts/pack/bundle.py" compare --catalog "$ROOT/catalog.json" --out "$OUT" > "$ROOT/out" 2>&1; }
unpacked() { # none | wrong: 목록의 linux-arm64 풀린 크기를 바꾼 사본
	python3 -I - "$CATALOG" "$ROOT/catalog.json" "$1" <<'PY'
import json, sys
c = json.load(open(sys.argv[1]))
for platform, p in c["packs"][1]["platforms"].items():
    if sys.argv[3] == "none":
        del p["unpacked"]
    elif platform == "linux-arm64":
        p["unpacked"] += 1
json.dump(c, open(sys.argv[2], "w"))
PY
}
unpacked none && compare; check "목록에 풀린 크기가 없으면 견주지 않는다" $?
unpacked wrong && ! compare && grep -q unpacked "$ROOT/out" && grep -q linux-arm64 "$ROOT/out"
check "목록의 풀린 크기가 묶음과 다르면 멈춘다" $?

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
grep -q 'gh release delete pack-kure-sparse-nano-1 --repo crispebble/orbit-mem' "$ROOT/out"
check "남은 초안을 사람이 지우는 명령을 알려 준다" $?
mv "$ROOT/release-exists" "$ROOT/release-gone"
: > "$ROOT/gh-unauthorized"
refused "gh가 401로 실패하면 없음으로 보지 않는다" "401"
mv "$ROOT/gh-unauthorized" "$ROOT/gh-authorized"

# git이 origin을 읽지 못하면 멈춘다.
REAL_GIT=$(command -v git)
mkdir -p "$ROOT/gitbin"
cat > "$ROOT/gitbin/git" <<EOF2
#!/bin/sh
if [ "\$1" = "\$(cat "$ROOT/git-fails")" ]; then echo "fatal: unable to access origin" >&2; exit 128; fi
exec "$REAL_GIT" "\$@"
EOF2
chmod +x "$ROOT/gitbin/git"
echo fetch > "$ROOT/git-fails"
PATH="$ROOT/gitbin:$PATH" refused "git fetch가 실패하면 멈춘다" "cannot fetch"
echo ls-remote > "$ROOT/git-fails"
PATH="$ROOT/gitbin:$PATH" refused "git ls-remote가 실패하면 멈춘다" "cannot read the tags"

if [ "$FAILS" -ne 0 ]; then echo "$FAILS failed"; exit 1; fi
echo "all passed"
