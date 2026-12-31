.PHONY: run check

# .env를 읽어 서버를 띄운다. 조회 서버는 docker compose up tracker 로 따로 띄운다.
run:
	set -a; . ./.env; set +a; go run ./cmd/my-delivery

check:
	test -z "$$(gofmt -l cmd internal web)"
	go vet ./...
	go test ./...
