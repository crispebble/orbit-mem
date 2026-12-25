#!/usr/bin/env bash
# Builds the four archives of the search model pack.
#
#   scripts/pack/build.sh --model DIR --ort DIR [--out dist/pack]
#
# --model  the folder convert.py wrote (body.onnx, head.onnx, vocab.bin)
# --ort    the folder with the four release files of ONNX Runtime listed in ort.sha256
# --out    where the archives, SHA256SUMS and catalog-values.json go (default: dist/pack of the
#          repository). Files of an earlier build there are removed first, so that a build that fails
#          at any later step leaves none. It must not be or lie inside --model or --ort.
#
# The encoder is built with the Go of $GO (default: go), without the settings of "go env -w" and
# without downloading: the modules must be in the module cache. The same input gives the same
# archives.
set -euo pipefail

here="$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
root="$(CDPATH= cd -- "$here/../.." && pwd -P)"

usage() {
	echo "usage: build.sh --model DIR --ort DIR [--out DIR]" >&2
	exit 2
}
model="" ort="" out="$root/dist/pack"
while [ $# -gt 0 ]; do
	[ $# -ge 2 ] || usage
	case "$1" in
	--model) model=$2 ;;
	--ort) ort=$2 ;;
	--out) out=$2 ;;
	*) usage ;;
	esac
	shift 2
done
[ -n "$model" ] && [ -n "$ort" ] && [ -n "$out" ] || usage
stop() {
	echo "build.sh: $*" >&2
	exit 1
}

# Old archives must not look like the result of this run, whatever step it fails at. Only the check
# that nothing of the input is removed comes before.
python3 -I "$here/bundle.py" outside --out "$out" "$model" "$ort"
rm -f "${out:?}/SHA256SUMS" "${out:?}/catalog-values.json" "${out:?}"/orbit-mem-pack-*.tar.gz

model="$(CDPATH= cd -- "$model" && pwd -P)"
ort="$(CDPATH= cd -- "$ort" && pwd -P)"
mkdir -p "$out"
out="$(CDPATH= cd -- "$out" && pwd -P)"

# shasum checks only what the list names: every file that will be read must be in it.
for name in osx-arm64-1.32.0.tgz linux-aarch64-1.32.0.tgz linux-x64-1.32.0.tgz win-x64-1.32.0.zip; do
	grep -Eq "^[0-9a-f]{64}  onnxruntime-$name\$" "$here/ort.sha256" || stop "ort.sha256 does not list onnxruntime-$name"
done
(cd "$ort" && shasum -a 256 --strict -c "$here/ort.sha256") >&2 ||
	stop "the files of ONNX Runtime in $ort are not those of ort.sha256"

# GOENV=off below would also forget a module cache that was moved with "go env -w".
modules="$("${GO:-go}" env GOMODCACHE)"
work="$(mktemp -d "${out:?}/.build.XXXXXX")"
trap 'rm -rf "${work:?}"' EXIT
mkdir "$work/result"

for platform in darwin-arm64 linux-arm64 linux-amd64 windows-amd64; do
	exe=orbit-mem-encoder
	case "$platform" in windows-*) exe=orbit-mem-encoder.exe ;; esac
	echo "build.sh: building the encoder for $platform" >&2
	# The settings that would change the program are fixed here. An empty GOFLAGS or GOEXPERIMENT
	# alone would let the value of "go env -w" through, hence GOENV=off.
	(cd "$root" && GOOS="${platform%-*}" GOARCH="${platform#*-}" CGO_ENABLED=0 GOENV=off GOFLAGS= GOWORK=off \
		GOEXPERIMENT= GOAMD64=v1 GOARM64=v8.0 GOPROXY=off GOMODCACHE="$modules" \
		"${GO:-go}" build -trimpath -buildvcs=false -o "$work/bin/$platform/$exe" ./cmd/orbit-mem-encoder) ||
		stop "cannot build the encoder for $platform. Nothing is downloaded here: if a module is missing, run \"go mod download\" first"
done

echo "build.sh: writing the archives" >&2
python3 -I "$here/bundle.py" pack --model "$model" --ort "$ort" --bin "$work/bin" --out "$work/result"
mv "$work/result/"* "$out/"
cat "$out/SHA256SUMS"
echo "build.sh: wrote $out" >&2
