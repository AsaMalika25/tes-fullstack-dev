.PHONY: demo run build test check bench
demo:
	go run ./cmd/demo
run:
	go run ./cmd/server
build:
	go build ./...
test:
	go test -race -count=10 ./...
check:
	go vet ./...
	go test -race -count=10 ./...
bench:
	go test ./internal/docproc -run '^$$' -bench . -benchmem
