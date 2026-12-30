# orbit-mem-server 이미지. 저장소 루트에서 짓는다:
#   docker build -f deploy/Dockerfile -t orbit-mem-server .
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /orbit-mem-server ./cmd/orbit-mem-server

FROM alpine:3.22
# TZ로 고른 시간대를 서버와 date가 함께 쓴다. Go에 시간대 자료를 넣는 방법(time/tzdata)은 date에 닿지 않는다.
RUN apk add --no-cache tzdata
RUN adduser -D -H -u 10001 orbit && install -d -o orbit -g orbit -m 0700 /data
COPY --from=build /orbit-mem-server /usr/local/bin/orbit-mem-server
USER orbit
ENV ORBIT_SERVER_DATA=/data
VOLUME /data
EXPOSE 8377
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s CMD wget -q -O /dev/null http://127.0.0.1:8377/healthz || exit 1
ENTRYPOINT ["orbit-mem-server"]
# compose 없이 docker run으로 켤 때는 명령 끝에 --public-url을 꼭 준다. 없으면 서버가 컨테이너 안의 IP로 첫 설정 링크를 만들어
# 밖에서 열 수 없다: docker run ... orbit-mem-server serve --listen 0.0.0.0:8377 --public-url http://192.168.0.10:8377
CMD ["serve", "--listen", "0.0.0.0:8377"]
