#!/usr/bin/env bash
# Builds the four archives of the search model pack.
#
#   scripts/pack/build.sh --model DIR --ort DIR [--out dist/pack]
#
# --model  the folder convert.py wrote (body.onnx, head.onnx, vocab.bin)
# --ort    the folder with the four release files of ONNX Runtime listed in ort.sha256
# --out    where the archives, SHA256SUMS and catalog-values.json go (default: dist/pack of the
#          repository). Files of an earlier build there are removed first.
#
# The encoder is built with the Go of $GO (default: go). The same input gives the same archives.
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
model="$(CDPATH= cd -- "$model" && pwd -P)"
ort="$(CDPATH= cd -- "$ort" && pwd -P)"
mkdir -p "$out"
out="$(CDPATH= cd -- "$out" && pwd -P)"

(cd "$ort" && shasum -a 256 -c "$here/ort.sha256") >&2 || {
	echo "build.sh: the files of ONNX Runtime in $ort are not those of ort.sha256" >&2
	exit 1
}

# A build that fails must not leave old archives that look like its result.
rm -f "${out:?}/SHA256SUMS" "${out:?}/catalog-values.json" "${out:?}"/orbit-mem-pack-*.tar.gz
work="$(mktemp -d "${out:?}/.build.XXXXXX")"
trap 'rm -rf "${work:?}"' EXIT
mkdir "$work/result"

for platform in darwin-arm64 linux-arm64 linux-amd64 windows-amd64; do
	exe=orbit-mem-encoder
	case "$platform" in windows-*) exe=orbit-mem-encoder.exe ;; esac
	echo "build.sh: building the encoder for $platform" >&2
	# The settings of the environment that would change the program are fixed here.
	(cd "$root" && GOOS="${platform%-*}" GOARCH="${platform#*-}" CGO_ENABLED=0 GOFLAGS= GOWORK=off GOEXPERIMENT= \
		GOAMD64=v1 GOARM64=v8.0 "${GO:-go}" build -trimpath -buildvcs=false -o "$work/bin/$platform/$exe" ./cmd/orbit-mem-encoder)
done

echo "build.sh: writing the archives" >&2
python3 -I "$here/bundle.py" pack --model "$model" --ort "$ort" --bin "$work/bin" --out "$work/result"
mv "$work/result/"* "$out/"
cat "$out/SHA256SUMS"
echo "build.sh: wrote $out" >&2
