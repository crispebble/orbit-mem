#!/usr/bin/env bash
# 릴리스 자산을 dist/에 만든다: 버전은 internal/version 기준이다.
#   scripts/release.sh            빌드 + 체크섬만(발행하지 않음)
#   scripts/release.sh --check-versions [루트]  세 버전 일치만 검사
#   scripts/release.sh --publish  빌드 뒤 태그 vX.Y.Z로 GitHub Release를 올린다(깨끗한 origin/main 끝에서, 확장팩 목록이 차 있을 때만)
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

# 세 버전(version.go, plugin.json, marketplace.json)이 같은지 검사한다. 인자: 저장소 루트
check_versions() {
	local root=$1 v_go v_plugin v_market
	v_go="$(sed -n 's/.*Version *= *"\([^"]*\)".*/\1/p' "$root/internal/version/version.go" | head -n1)"
	v_plugin="$(sed -n 's/.*"version" *: *"\([^"]*\)".*/\1/p' "$root/plugin/.claude-plugin/plugin.json" | head -n1)"
	v_market="$(sed -n 's/.*"version" *: *"\([^"]*\)".*/\1/p' "$root/.claude-plugin/marketplace.json" | head -n1)"
	if [[ -z "$v_go" || "$v_go" != "$v_plugin" || "$v_go" != "$v_market" ]]; then
		echo "버전이 서로 다릅니다:" >&2
		echo "  internal/version/version.go: '$v_go'" >&2
		echo "  plugin/.claude-plugin/plugin.json: '$v_plugin'" >&2
		echo "  .claude-plugin/marketplace.json: '$v_market'" >&2
		return 1
	fi
}

# 확장팩 목록이 비어 있으면 사용자가 확장팩을 설치할 수 없는 판이 나간다.
check_catalog() {
	python3 -I - internal/pack/catalog.json <<'PY'
import json, sys
path = sys.argv[1]
with open(path, encoding="utf-8") as f:
    packs = json.load(f)["packs"]
empty = ["%s %s %s" % (p["name"], p["version"], name) for p in packs for name, d in sorted(p["platforms"].items())
         if not (d.get("url") and d.get("size") and d.get("sha256"))]
empty += ["%s %s: 플랫폼이 없음" % (p["name"], p["version"]) for p in packs if not p["platforms"]]
if not packs:
    empty = ["확장팩이 하나도 없음"]
if empty:
    print("%s에 주소, 크기, SHA-256이 빈 곳이 있어 올리지 않습니다. 확장팩 묶음을 먼저 공개하고 그 값을 적으세요:" % path, file=sys.stderr)
    for e in empty:
        print("  " + e, file=sys.stderr)
    sys.exit(1)
PY
}
if [[ "${1:-}" == "--check-versions" ]]; then
	check_versions "${2:-.}" || exit 1
	echo "버전 일치"; exit 0
fi
check_versions . || exit 1
if [[ "${1:-}" == "--publish" ]]; then check_catalog || exit 1; fi

VERSION="$(sed -n 's/.*Version *= *"\([^"]*\)".*/\1/p' internal/version/version.go | head -n1)"
[[ "$VERSION" =~ ^0\.[0-9]+\.[0-9]+$ ]] || { echo "버전을 읽지 못했거나 0.x가 아닙니다: '$VERSION'" >&2; exit 1; }
COMMIT="$(git rev-parse HEAD)"
DIST="dist/$VERSION"
rm -rf "$DIST"; mkdir -p "$DIST"

build() { # os arch ext
	local os=$1 arch=$2 name="orbit-mem-$VERSION-$1-$2" bin=orbit-mem
	[[ $os == windows ]] && bin=orbit-mem.exe
	local stage="$DIST/$name"; mkdir -p "$stage"
	GOOS=$os GOARCH=$arch CGO_ENABLED=0 go build -trimpath -o "$stage/$bin" ./cmd/orbit-mem
	cp README.md "$stage/"
	if [[ $os == windows ]]; then (cd "$DIST" && zip -qr "$name.zip" "$name"); else tar -C "$DIST" -czf "$DIST/$name.tar.gz" "$name"; fi
	rm -rf "$stage"
}
build darwin arm64
build darwin amd64
build linux arm64
build linux amd64
# 서버 제품: 같은 판을 다른 이름의 자산으로 낸다(docs/server.md)
build_server() { # os arch
	local name="orbit-mem-server-$VERSION-$1-$2"
	local stage="$DIST/$name"; mkdir -p "$stage"
	GOOS=$1 GOARCH=$2 CGO_ENABLED=0 go build -trimpath -o "$stage/orbit-mem-server" ./cmd/orbit-mem-server
	cp docs/server.md "$stage/"
	if [[ $1 == darwin ]]; then cp deploy/com.orbit-mem.server.plist "$stage/"; else cp deploy/orbit-mem-server.service "$stage/"; fi
	tar -C "$DIST" -czf "$DIST/$name.tar.gz" "$name"
	rm -rf "$stage"
}
build_server darwin arm64
build_server darwin amd64
build_server linux arm64
build_server linux amd64
build windows amd64 # Windows는 빌드만 한다(설치는 확인하지 않는다)
(cd "$DIST" && shasum -a 256 orbit-mem-* > SHA256SUMS)
echo "빌드 완료: $DIST (commit $COMMIT)"; cat "$DIST/SHA256SUMS"

[[ "${1:-}" == "--publish" ]] || exit 0
[[ -z "$(git status --porcelain)" ]] || { echo "작업 트리가 깨끗하지 않습니다." >&2; exit 1; }
git fetch -q origin main
[[ "$COMMIT" == "$(git rev-parse origin/main)" ]] || { echo "HEAD가 origin/main 끝이 아닙니다." >&2; exit 1; }
gh release create "v$VERSION" --target "$COMMIT" --title "orbit-mem $VERSION" --notes-file "${RELEASE_NOTES:-/dev/null}" "$DIST"/orbit-mem-* "$DIST/SHA256SUMS"
