#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$( cd "$( dirname "${BASH_SOURCE[0]}" )" && pwd )"
cd "$SCRIPT_DIR"

BIN_NAME="GoWebDebugTool"
CONF_FILE="./${BIN_NAME}.conf"

# ========== 端口 / 实例工具函数 ==========

# port_is_used PORT — 返回 0 表示端口已被占用，1 表示可用
port_is_used() {
  local port="$1"
  if command -v ss >/dev/null 2>&1; then
    ss -tlnp 2>/dev/null | grep -qE "[:.]${port}(\s|$)" && return 0
  elif command -v netstat >/dev/null 2>&1; then
    netstat -tlnp 2>/dev/null | grep -qE "[:.]${port}(\s|$)" && return 0
  elif command -v lsof >/dev/null 2>&1; then
    lsof -iTCP:"${port}" -sTCP:LISTEN 2>/dev/null | grep -q LISTEN && return 0
  fi
  return 1
}

# find_next_free_port BASE_PORT — 从 BASE_PORT 开始，依次递增找空闲端口
find_next_free_port() {
  local port="$1"
  local max=$((port + 50))
  while [ "$port" -lt "$max" ]; do
    if ! port_is_used "$port"; then
      echo "$port"
      return 0
    fi
    echo "  ℹ️  port $port is occupied, trying next..." >&2
    port=$((port + 1))
  done
  echo ""
  return 1
}

# get_listen_port CONF_FILE — 从配置文件读取 listen_port
# 空文件/读取失败时返回默认值 28999，确保调用方始终得到有效的端口号。
get_listen_port() {
  local conf="$1"
  local port=""
  if command -v jq >/dev/null 2>&1; then
    port="$(jq -r '.listen_port // 28999' "$conf" 2>/dev/null)"
  elif command -v python3 >/dev/null 2>&1; then
    port="$(python3 -c "import json,sys;print(json.load(open(sys.argv[1])).get('listen_port',28999))" "$conf" 2>/dev/null)"
  else
    port="$(grep -oE '"listen_port"\s*:\s*[0-9]+' "$conf" 2>/dev/null | grep -oE '[0-9]+' | head -n1)"
  fi
  # 防御：空文件、jq 输出 "null"、解析失败等情况 → 回退默认值
  if [[ -z "${port}" ]] || [[ "${port}" == "null" ]] || ! [[ "${port}" =~ ^[0-9]+$ ]]; then
    echo "28999"
  else
    echo "${port}"
  fi
}

# get_instance_name — 从脚本目录名提取实例名（最后两级路径，用连字符连接）
get_instance_name() {
  local parent
  parent="$(basename "$SCRIPT_DIR")"
  echo "$parent"
}

# ========== 实例名 ==========
INSTANCE_NAME="${INSTANCE_NAME:-$(get_instance_name)}"
echo "🔧 Instance: ${INSTANCE_NAME}"

# ========== Step 0: 确定当前端口并生成实例 PID 文件名 ==========
# 空文件（0 字节）视为缺失：程序启动时会自动写入默认配置。
# 这里也做防御，避免后续 jq/python3 解析空文件出现意外行为。
if [[ ! -f "${CONF_FILE}" ]] || [[ ! -s "${CONF_FILE}" ]]; then
  LISTEN_PORT="28999"
  if [[ -f "${CONF_FILE}" ]] && [[ ! -s "${CONF_FILE}" ]]; then
    echo "  ⚠️  config file is empty, will use defaults (port 28999)"
  fi
else
  LISTEN_PORT="$(get_listen_port "${CONF_FILE}")"
fi

# PID 文件名包含端口号，支持多实例隔离
PID_FILE="./${BIN_NAME}.${LISTEN_PORT}.pid"

echo "▶ Step 1: stopping any running instance (port=${LISTEN_PORT})..."
if [[ -x "./${BIN_NAME}" ]]; then
  if [[ -f "${PID_FILE}" ]]; then
    OLD_PID="$(cat "${PID_FILE}" 2>/dev/null || true)"
    if [[ -n "${OLD_PID:-}" ]] && kill -0 "${OLD_PID}" 2>/dev/null; then
      echo "  sending SIGTERM to PID ${OLD_PID}"
      kill -TERM "${OLD_PID}" 2>/dev/null || true
      for _ in 1 2 3 4 5; do
        if kill -0 "${OLD_PID}" 2>/dev/null; then
          sleep 1
        else
          break
        fi
      done
      if kill -0 "${OLD_PID}" 2>/dev/null; then
        echo "  SIGTERM did not stop PID ${OLD_PID}; sending SIGKILL"
        kill -KILL "${OLD_PID}" 2>/dev/null || true
      fi
      sleep 1
      STRAY_CHROME="$(pgrep -P "${OLD_PID}" -f -x chrome 2>/dev/null || true)"
      if [[ -n "${STRAY_CHROME}" ]]; then
        echo "  killing stray Chrome children of PID ${OLD_PID}: ${STRAY_CHROME}"
        # shellcheck disable=SC2086
        kill -KILL ${STRAY_CHROME} 2>/dev/null || true
      fi
      STRAY_CHROMIUM="$(pgrep -P "${OLD_PID}" -f -x chromium 2>/dev/null || true)"
      if [[ -n "${STRAY_CHROMIUM}" ]]; then
        echo "  killing stray Chromium children of PID ${OLD_PID}: ${STRAY_CHROMIUM}"
        # shellcheck disable=SC2086
        kill -KILL ${STRAY_CHROMIUM} 2>/dev/null || true
      fi
    fi
    rm -f "${PID_FILE}"
  else
    echo "  (no pid file, nothing to stop)"
  fi
fi
echo "✅ stop step finished"

echo "▶ Step 2: building ${BIN_NAME}..."
if ! go build -o "${BIN_NAME}" .; then
  echo "❌ build failed"
  exit 1
fi
echo "✅ build ok"

echo "▶ Step 3: checking port and preparing config..."
CONFIGURED_PORT="$(get_listen_port "${CONF_FILE}")"
FREE_PORT="$(find_next_free_port "${CONFIGURED_PORT}")"

if [[ -z "${FREE_PORT}" ]]; then
  echo "❌ no free port found starting from ${CONFIGURED_PORT} (tried 50 ports)"
  exit 1
fi

# 端口改变时更新配置文件（用 jq 或 python3）
if [[ "${FREE_PORT}" != "${CONFIGURED_PORT}" ]]; then
  echo "  ⚠️  port ${CONFIGURED_PORT} occupied, using port ${FREE_PORT} instead"
  if command -v jq >/dev/null 2>&1; then
    tmp_conf="${CONF_FILE}.tmp.$$"
    jq --argjson p "${FREE_PORT}" '.listen_port = $p' "${CONF_FILE}" > "$tmp_conf"
    mv "$tmp_conf" "${CONF_FILE}"
  elif command -v python3 >/dev/null 2>&1; then
    python3 -c "
import json, sys
with open(sys.argv[1]) as f: d = json.load(f)
d['listen_port'] = int(sys.argv[2])
with open(sys.argv[1], 'w') as f: json.dump(d, f, indent=2)
" "${CONF_FILE}" "${FREE_PORT}"
  fi
fi

# PID 文件名根据实际端口更新（脚本侧用，不写回 conf）
PID_FILE="./${BIN_NAME}.${FREE_PORT}.pid"
LOG_FILE="./${BIN_NAME}.${FREE_PORT}.log"
# 注：不要把 ${LOG_FILE} 写回 ${CONF_FILE}，运行时文件名端口化由
# main.go 的 cfg.EffectiveLogFile(port) 派生；conf 始终是用户配置面。

echo "▶ Step 4: starting new service (detached, port=${FREE_PORT})..."
"./${BIN_NAME}" -d --instance-name "${INSTANCE_NAME}" --port "${FREE_PORT}"
echo "✅ launch invoked"

echo "▶ Step 5: waiting for pid file (up to 5s)..."
NEW_PID=""
for _ in 1 2 3 4 5; do
  if [[ -f "${PID_FILE}" ]]; then
    NEW_PID="$(cat "${PID_FILE}" 2>/dev/null || true)"
    if [[ -n "${NEW_PID}" ]]; then
      break
    fi
  fi
  sleep 1
done

if [[ -z "${NEW_PID}" ]]; then
  echo "❌ pid file not found after 5s"
  exit 1
fi

echo "✅ ${BIN_NAME} running (instance=${INSTANCE_NAME}, pid=${NEW_PID}, port=${FREE_PORT})"
