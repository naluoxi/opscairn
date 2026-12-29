# OpsCairn 开发入口。四个 Go module 由 go.work 串联，根目录命令全覆盖。

GO ?= go
AGENT_VERSION ?= 0.0.1-dev
PANEL_BUILD_COMMIT ?= $(shell git rev-parse HEAD)

# 模块目录显式列出：go.work 工作区模式下，根的 ./... 不匹配任何 module。
MODULES := ./proto/... ./controlplane/... ./agent/... ./sandbox/...

.PHONY: help build test vet fmt tidy proto run clean ci-check ci-verify ci-build fmt-check build-linux build-panel-linux build-agent-arm sandbox-assets web-build web-assets web-assets-clean

help:
	@echo "build  构建全部 module"
	@echo "test   运行全部测试"
	@echo "vet    静态检查"
	@echo "fmt    gofmt 格式化"
	@echo "tidy   整理各 module 依赖"
	@echo "proto  由 agent.proto 生成 Go 代码（需 protoc 与两个 Go 插件）"
	@echo "sandbox-assets  构建 Linux Connector 安装包和带校验值的安装脚本"
	@echo "run    本地运行控制端（需先复制 config.example.yaml 为 config.yaml）"
	@echo "clean  清理构建产物"

PROTO_FILES := $(wildcard proto/*/v*/*.proto)

proto:
	PATH="$(shell go env GOPATH)/bin:$$PATH" buf generate

build:
	$(GO) build $(MODULES)

test:
	$(GO) test $(MODULES)

vet:
	$(GO) vet $(MODULES)

fmt:
	$(GO) fmt $(MODULES)

tidy:
	cd proto && $(GO) mod tidy
	cd controlplane && $(GO) mod tidy
	cd agent && $(GO) mod tidy
	cd sandbox && $(GO) mod tidy

run:
	$(GO) run ./controlplane/cmd/controlplane -config config.yaml

# ---- CI/CD ----
# 静态构建统一 CGO_ENABLED=0：CI 与目标机都不需要系统级构建依赖。
# -trimpath 去掉本机路径，保证同一提交两次构建产物一致（可复现）。

ci-check: fmt-check vet test build-linux

# Mandatory CI entrypoint: requires disposable PostgreSQL and builds only after
# all uncached real-database/race tests pass. Ordinary build remains DB-free.
ci-verify:
	scripts/ci/check.sh

fmt-check:
	@out=$$(gofmt -l ./controlplane ./agent ./proto ./sandbox); \
	if [ -n "$$out" ]; then echo "gofmt 未合规:"; echo "$$out"; exit 1; fi

build-panel-linux:
	mkdir -p dist/linux-amd64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -buildvcs=false -ldflags '-X github.com/naluoxi/opscairn/controlplane/internal/agentinstall.buildCommit=$(PANEL_BUILD_COMMIT)$(if $(PANEL_BUILD_VERSION), -X github.com/naluoxi/opscairn/controlplane/internal/agentapi.serverVersion=$(PANEL_BUILD_VERSION))' -o dist/linux-amd64/controlplane ./controlplane/cmd/controlplane

build-linux: build-panel-linux sandbox-assets
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags '-X main.version=$(AGENT_VERSION)' -o dist/linux-amd64/opscairn-agent ./agent/cmd/agent

build-agent-arm:
	mkdir -p dist/linux-armv7
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 $(GO) build -trimpath -ldflags '-X main.version=$(AGENT_VERSION)' -o dist/linux-armv7/opscairn-agent ./agent/cmd/agent

sandbox-assets:
	python3 scripts/ci/sandbox_assets.py

# CI 验证 Linux amd64 控制端能嵌入 Vue 产物与七平台 Agent 清单。
ci-build: sandbox-assets
	python3 scripts/ci/agent_assets.py --build-panel

web-build:
	cd web && pnpm install --frozen-lockfile && pnpm run build

# 把已构建的 web/dist 同步到控制端嵌入目录；构建脚本在编译
# 控制端前调用，构建结束再清理，产物不入库。
web-assets:
	python3 scripts/ci/web_assets.py

web-assets-clean:
	python3 scripts/ci/web_assets.py --clean

clean:
	python3 scripts/ci/web_assets.py --clean
	rm -f controlplane/controlplane agent/agent
	rm -rf dist
