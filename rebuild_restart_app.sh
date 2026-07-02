#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$( cd "$( dirname "${BASH_SOURCE[0]}" )" && pwd )"
cd "$SCRIPT_DIR"

BIN_NAME="GoWebDebugTool"
PID_FILE="./${BIN_NAME}.pid"
CONF_FILE="./${BIN_NAME}.conf"

echo "▶ Step 1: stopping any running instance..."
if [[ -x "./${BIN_NAME}" ]]; then
  "./${BIN_NAME}" -u || true
fi

if [[ -f "${PID_FILE}" ]]; then
  OLD_PID="$(cat "${PID_FILE}" 2>/dev/null || true)"
  if [[ -n "${OLD_PID:-}" ]] && kill -0 "${OLD_PID}" 2>/dev/null; then
    echo "▶ sending SIGTERM to PID ${OLD_PID}"
    kill -TERM "${OLD_PID}" 2>/dev/null || true
    for _ in 1 2 3 4 5; do
      if kill -0 "${OLD_PID}" 2>/dev/null; then
        sleep 1
      else
        break
      fi
    done
    if kill -0 "${OLD_PID}" 2>/dev/null; then
      echo "▶ SIGTERM did not stop PID ${OLD_PID}; sending SIGKILL"
      kill -KILL "${OLD_PID}" 2>/dev/null || true
    fi
    # 上一次进程被 SIGKILL 跳过 allocCancel：扫残留 Chrome 子进程兜底。
    # 只杀 "父进程是 OLD_PID" 的 Chrome，避免误杀用户工作流里的浏览器。
    sleep 1
    STRAY_CHROME="$(pgrep -P "${OLD_PID}" -f -x chrome 2>/dev/null || true)"
    if [[ -n "${STRAY_CHROME}" ]]; then
      echo "▶ killing stray Chrome children of PID ${OLD_PID}: ${STRAY_CHROME}"
      # shellcheck disable=SC2086
      kill -KILL ${STRAY_CHROME} 2>/dev/null || true
    fi
    STRAY_CHROMIUM="$(pgrep -P "${OLD_PID}" -f -x chromium 2>/dev/null || true)"
    if [[ -n "${STRAY_CHROMIUM}" ]]; then
      echo "▶ killing stray Chromium children of PID ${OLD_PID}: ${STRAY_CHROMIUM}"
      # shellcheck disable=SC2086
      kill -KILL ${STRAY_CHROMIUM} 2>/dev/null || true
    fi
  fi
  rm -f "${PID_FILE}"
fi
echo "✅ stop step finished"

echo "▶ Step 2: building ${BIN_NAME}..."
if ! go build -o "${BIN_NAME}" .; then
  echo "❌ build failed"
  exit 1
fi
echo "✅ build ok"

echo "▶ Step 3: starting new service (detached)..."
"./${BIN_NAME}" -d
echo "✅ launch invoked"

echo "▶ Step 4: waiting for pid file (up to 5s)..."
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

LISTEN_PORT=""
if [[ -f "${CONF_FILE}" ]]; then
  if command -v jq >/dev/null 2>&1; then
    LISTEN_PORT="$(jq -r '.listen_port' "${CONF_FILE}" 2>/dev/null || true)"
  elif command -v python3 >/dev/null 2>&1; then
    LISTEN_PORT="$(python3 -c "import json,sys;print(json.load(open('${CONF_FILE}')).get('listen_port',''))" 2>/dev/null || true)"
  else
    LISTEN_PORT="$(grep -E '"listen_port"' "${CONF_FILE}" | sed -E 's/.*"listen_port"[[:space:]]*:[[:space:]]*([0-9]+).*/\1/' | head -n1)"
  fi
fi

echo "✅ ${BIN_NAME} running (pid=${NEW_PID}, port=${LISTEN_PORT:-unknown})"
