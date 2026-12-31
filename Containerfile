FROM docker.io/library/golang:1.26-alpine AS build
ENV GOTOOLCHAIN=auto CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
COPY web web
RUN go build -trimpath -ldflags "-s -w" -o /out/my-delivery ./cmd/my-delivery

# 헬스체크가 컨테이너 안에서 wget을 쓴다
FROM docker.io/library/alpine:3.22
COPY --from=build /out/my-delivery /usr/local/bin/my-delivery
ENV DATA_DIR=/data PORT=8080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/my-delivery"]
