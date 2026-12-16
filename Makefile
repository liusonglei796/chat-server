GOHOSTOS := $(shell go env GOHOSTOS)
GOHOSTARCH := $(shell go env GOHOSTARCH)
GOPATH := $(shell go env GOPATH)
VERSION := $(shell git describe --tags --always 2>/dev/null || echo "dev")
SERVICES := user_service friendship_service group_service message_service connector cdc_service
WIRE_SERVICES := user_service friendship_service group_service message_service connector
export PATH := $(GOPATH)/bin:$(PATH)

ifeq ($(GOHOSTOS), windows)
	Git_Bash := $(subst \,/,$(subst cmd\,bin\bash.exe,$(dir $(shell where git))))
	API_PROTO_FILES := $(shell $(Git_Bash) -c "find api/proto -name '*.proto'")
else
	API_PROTO_FILES := $(shell find api/proto -name '*.proto')
endif

.PHONY: init
init: ## Install protobuf, kratos, and wire tools
	go install google.golang.org/protobuf/cmd/protoc-gen-go@latest
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@latest
	go install github.com/go-kratos/kratos/cmd/protoc-gen-go-http/v2@latest
	go install github.com/go-kratos/kratos/cmd/protoc-gen-go-errors/v2@latest
	go install github.com/go-kratos/kratos/cmd/kratos/v2@latest
	go install github.com/google/wire/cmd/wire@latest

.PHONY: api
api: ## Compile proto files into api/gen
	protoc --proto_path=./api/proto \
	       --proto_path=./third_party \
	       --go_out=module=chat_server/api/gen:./api/gen \
	       --go-grpc_out=module=chat_server/api/gen:./api/gen \
	       --go-http_out=module=chat_server/api/gen:./api/gen \
	       --go-errors_out=module=chat_server/api/gen:./api/gen \
	       $(API_PROTO_FILES)

.PHONY: generate
generate: ## Generate Wire dependency injection files across ./app/...
	wire $(addprefix ./app/,$(addsuffix /cmd/server,$(WIRE_SERVICES)))

.PHONY: build
build: ## Build all service binaries into ./bin/
	mkdir -p ./bin && for svc in $(SERVICES); do \
		go build -ldflags "-X main.Version=$(VERSION)" -o ./bin/$$svc ./app/$$svc/cmd/server || exit 1; \
	done

.PHONY: run-%
run-%: ## Run a service locally (e.g. make run-user_service)
	go run ./app/$*/cmd/server

.PHONY: test
test: ## Run all Go tests
	go test ./...

.PHONY: vet
vet: ## Run go vet across the entire module
	go vet ./...

.PHONY: clean
clean: ## Remove compiled binaries in ./bin
	rm -rf ./bin

.PHONY: all
all: api generate build ## Regenerate APIs, run codegen, and build all services

.PHONY: help
help: ## Show this help message
	@echo ''
	@echo 'Usage:'
	@echo '  make [target]'
	@echo ''
	@echo 'Targets:'
	@awk 'BEGIN {FS = ":.*?## "} /^[a-zA-Z0-9_%-]+:.*?## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.DEFAULT_GOAL := help
