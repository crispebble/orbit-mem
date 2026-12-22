#!/bin/sh
# affected.sh 시험. 이 저장소의 실제 패키지 그래프(go list)로 확인한다.
set -u
HERE="$(cd "$(dirname "$0")" && pwd)"
AFFECTED="$HERE/affected.sh"
M=github.com/crispebble/orbit-mem

PASS=0; FAIL=0
ok() { PASS=$((PASS + 1)); echo "ok   - $1"; }
bad() { FAIL=$((FAIL + 1)); echo "FAIL - $1"; }
has() { printf '%s\n' "$1" | grep -qx "$2"; }

out=$(cd "$HERE/.." && sh "$AFFECTED" ./internal/update); code=$?
[ "$code" -eq 0 ] && ok "바뀐 패키지 하나면 종료 0" || bad "종료 $code"
has "$out" "$M/internal/update" && ok "바뀐 패키지를 넣는다" || bad "바뀐 패키지가 없다: $out"
has "$out" "$M/cmd/orbit-mem" && ok "그것을 쓰는 패키지를 넣는다" || bad "쓰는 패키지가 없다: $out"
has "$out" "$M/internal/i18n" && bad "쓰지 않는 패키지를 넣었다: $out" || ok "쓰지 않는 패키지는 넣지 않는다"

out=$(cd "$HERE/.." && sh "$AFFECTED" ./internal/version ./internal/update)
has "$out" "$M/internal/memplugin" && has "$out" "$M/cmd/orbit-mem" && ok "여러 패키지는 합친다" || bad "합치지 않았다: $out"
[ "$(printf '%s\n' "$out" | sort | uniq -d)" = "" ] && ok "한 번씩만 낸다" || bad "겹쳐 냈다"

out=$(cd "$HERE/.." && sh "$AFFECTED" ./internal/testtier)
has "$out" "$M/internal/testtier" && has "$out" "$M/internal/memory" && ok "시험만 쓰는 패키지도 따라간다" || bad "시험 import를 놓쳤다: $out"

(cd "$HERE/.." && sh "$AFFECTED" >/dev/null 2>&1); code=$?
[ "$code" -eq 2 ] && ok "인자가 없으면 사용법 오류 2" || bad "인자 없이 종료 $code"

(cd "$HERE/.." && sh "$AFFECTED" ./internal/nope >/dev/null 2>&1); code=$?
[ "$code" -ne 0 ] && ok "없는 패키지는 실패" || bad "없는 패키지가 통과했다"

echo "pass=$PASS fail=$FAIL"
[ "$FAIL" -eq 0 ]
