#!/bin/sh
# 바뀐 패키지와, 그 패키지를 쓰는(시험 import 포함) 이 모듈의 패키지를 한 줄에 하나씩 낸다.
#   sh scripts/affected.sh ./internal/memory [./internal/host …]
# go list가 따르는 것은 import뿐이다. 설정·고정 자료·스키마를 바꿨으면 AGENTS.md 「넓게 돌릴 경로」를 본다.
set -eu
if [ "$#" -eq 0 ]; then
	echo "usage: sh scripts/affected.sh <package>..." >&2
	exit 2
fi
want=$(go list "$@") # 인자는 부른 폴더 기준이다. 없는 패키지면 여기서 멈춘다
cd "$(dirname "$0")/.."
want=$(printf '%s\n' "$want" | tr '\n' ' ')
{
	printf '%s\n' $want
	# 시험 꼴(ForTest가 있는 것)의 Deps에는 시험 import까지 들어 있다. "pkg [pkg.test]" 꼴은 앞만 본다.
	go list -test -f '{{if .ForTest}}{{.ForTest}}{{range .Deps}}|{{.}}{{end}}{{end}}' ./... |
		awk -F'|' -v want="$want" '
			BEGIN { n = split(want, w, " "); for (i = 1; i <= n; i++) W[w[i]] = 1 }
			NF { for (i = 2; i <= NF; i++) { d = $i; sub(/ \[.*/, "", d); if (d in W) { print $1; break } } }'
} | sort -u
