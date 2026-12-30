#!/usr/bin/env bash
# 本地一次跑齐 CI 门禁。与 CI 口径的差别只在环境：Go 构建缓存落在仓库内 .cache/，
# 浏览器二进制读用户缓存。门禁内容与 .github/workflows/ci.yml 保持一致。
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd); cd "$ROOT"
export PATH="/usr/local/go/bin:$PATH"
export GOCACHE="$ROOT/.cache/gocache" GOMODCACHE="$HOME/go/pkg/mod"
export PLAYWRIGHT_BROWSERS_PATH="${HOME}/.cache/ms-playwright"

# go job
test -z "$(gofmt -l cmd internal test)"
# 依赖与构建门槛：禁止第三方 cgo 依赖，并校验 CGO_ENABLED=0 下全量可构建。
# 检测 cgo 时显式启用 CGO_ENABLED=1（否则 go list 看不到 CgoFiles），并排除标准库自带的 cgo 文件。
cgo_deps=$(CGO_ENABLED=1 go list -deps -f '{{if and .CgoFiles (not .Standard)}}{{.ImportPath}}{{end}}' ./... | sed '/^$/d' | sort -u)
if [ -n "$cgo_deps" ]; then
  echo "检测到依赖 cgo 的第三方包：" >&2
  echo "$cgo_deps" >&2
  exit 1
fi
CGO_ENABLED=0 go build ./...
go build ./...
go vet ./...
go test -race ./... -count=1 -timeout 30m

# e2e job（matrix: sqlite / mysql / postgres；默认镜像与 CI 的 postgres:16 一致）
AIGATE_E2E_DB_TYPE=sqlite bash test/e2e/run.sh
AIGATE_E2E_DB_TYPE=mysql bash test/e2e/run.sh
AIGATE_E2E_DB_TYPE=postgres AIGATE_E2E_POSTGRES_IMAGE="${AIGATE_E2E_POSTGRES_IMAGE:-postgres:16}" bash test/e2e/run.sh

# webui job：pnpm build 内含 tsc -b（类型检查），单测单独一步
pnpm --dir webui build
pnpm --dir webui test

# 浏览器 e2e，放在 pnpm build 之后：run.sh 自己构建二进制（嵌入 dist）并起服务
bash webui/e2e/run.sh
