.PHONY: build
build:
	go build ./...

.PHONY: test
test:
	go test ./...

.PHONY: test-verbose
test-verbose:
	go test -v ./...

.PHONY: fmt
fmt:
	go fmt ./...

.PHONY: vet
vet:
	go vet ./...

.PHONY: check
check: fmt vet test

.PHONY: check-quiet
check-quiet:
	@. ../hack/run_silent.sh && print_header "geminicli-go" "Go checks"
	@. ../hack/run_silent.sh && run_with_quiet "Format check passed" "go fmt ./..."
	@. ../hack/run_silent.sh && run_with_quiet "Vet check passed" "go vet ./..."
	@. ../hack/run_silent.sh && run_silent_with_test_count "Tests passed" "go test -json ./..." "go"
