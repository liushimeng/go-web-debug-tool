#!/usr/bin/env bash
# chrome_plugin_none_cdp/scripts/upgrade_bridge.sh
# 插件桥接升级（把人工步骤收敛成一条命令，带安全检查）：
#   1. 把新版编译到 <二进制>.new —— 不能直接覆盖正在运行的二进制：本机 go build -o 是原地覆盖（inode 不变），
#      macOS 会让运行中的旧进程因代码签名失效被 SIGKILL，等于把在途管线打断；
#   2. 查 /v1/pages/list，还有受管标签页（别的会话在用）就拒绝，除非 --force；
#   3. 停旧桥接进程 → mv 新二进制 → 后台启动（日志 /tmp/gowebplugin-bridge.log）；
#   4. 等扩展重连，打印 version_match（扩展落后于桥接时桥接会自动让它重载一次，这里等到 ok 为止）。
#
# 用法：chrome_plugin_none_cdp/scripts/upgrade_bridge.sh [-c 配置文件] [-o 二进制路径] [-f]
#   默认 -c /tmp/gowebplugin-bridge.conf  -o /tmp/gowebplugin
# 退出码：0 成功且版本匹配；2 编译/配置失败；3 有受管页在用（未动任何东西）；4 新进程没能起来；
#         5 桥接已启动但扩展尚未连上 / 匹配（看诊断页，扩展 < 0.5.0 需人工重载）
set -euo pipefail

CONF="/tmp/gowebplugin-bridge.conf"
OUT="/tmp/gowebplugin"
FORCE=0
while getopts "c:o:fh" opt; do
  case "$opt" in
    c) CONF="$OPTARG" ;;
    o) OUT="$OPTARG" ;;
    f) FORCE=1 ;;
    *) sed -n '2,14p' "$0"; exit 1 ;;
  esac
done
ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
LOG="${GOWEBPLUGIN_LOG:-/tmp/gowebplugin-bridge.log}"

# conf_field <python 表达式，变量 c 是配置字典>
conf_field() {
  python3 -c 'import json,sys; c=json.load(open(sys.argv[1])); print(eval(sys.argv[2]))' "$CONF" "$1"
}
# status_field <python 表达式，变量 d 是 /v1/status 的 data；桥接不可达时输出空串
status_field() {
  { curl -s -m 5 -X POST "$BASE/v1/status" -H "Authorization: Bearer $TOKEN" \
    -H 'Content-Type: application/json' -d '{}' 2>/dev/null \
    | python3 -c 'import json,sys
try:
    print(eval(sys.argv[1], {}, {"d": json.load(sys.stdin).get("data") or {}}))
except Exception:
    print("")' "$1"; } || true
}
[ -f "$CONF" ] || { echo "找不到桥接配置 $CONF（先启动一次 gowebplugin 让它生成，或用 -c 指定）"; exit 2; }
TOKEN="$(conf_field 'c["auth_token"]')"
BASE="$(conf_field '"http://%s:%d" % (c["listen_host"], c["listen_port"])')"

echo "== 1/4 编译新版到 ${OUT}.new（不碰正在运行的二进制）"
(cd "$ROOT" && go build -o "${OUT}.new" ./chrome_plugin_none_cdp/cmd/gowebplugin) || { echo "编译失败"; exit 2; }
echo "   新版：$("${OUT}.new" -v)"

echo "== 2/4 检查共享桥接上有没有别人的受管标签页"
# 桥接没在跑时 curl 会失败（此时也没有受管页），所以整段 || true
PAGES="$({ curl -s -m 5 -X POST "$BASE/v1/pages/list" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{}' 2>/dev/null \
  | python3 -c 'import json,sys
try:
    print(len((json.load(sys.stdin).get("data") or {}).get("pages") or []))
except Exception:
    print(0)'; } || true)"
if [ "$PAGES" != "0" ] && [ "$FORCE" = "0" ]; then
  rm -f "${OUT}.new"
  echo "有 ${PAGES:-?} 个受管标签页在用（别的会话的管线），现在重启会打断它们。等空闲后再跑，或确认无人使用后加 -f。"
  exit 3
fi
[ "$PAGES" != "0" ] && echo "   （-f：忽略 $PAGES 个受管页，强制重启）"

echo "== 3/4 停旧桥接 → 换二进制 → 后台启动"
OLD="$(pgrep -f "^${OUT} -c ${CONF}\$" || true)"
if [ -n "$OLD" ]; then
  echo "   停止旧进程 $OLD"
  kill $OLD
  for _ in 1 2 3 4 5; do pgrep -f "^${OUT} -c ${CONF}\$" >/dev/null 2>&1 || break; sleep 1; done
  pgrep -f "^${OUT} -c ${CONF}\$" >/dev/null 2>&1 && { kill -9 $OLD; sleep 1; }
fi
mv "${OUT}.new" "$OUT"
nohup "$OUT" -c "$CONF" >> "$LOG" 2>&1 &
disown
sleep 2
pgrep -f "^${OUT} -c ${CONF}\$" >/dev/null 2>&1 || { echo "新桥接没有起来，看日志：$LOG"; exit 4; }
echo "   运行中：$("$OUT" -v)，日志 $LOG"

WAIT_SECONDS="${GOWEBPLUGIN_WAIT_SECONDS:-120}"
echo "== 4/4 等扩展重连并核对版本匹配（最多 ${WAIT_SECONDS} 秒）"
for _ in $(seq 1 $((WAIT_SECONDS / 2))); do
  MATCH="$(status_field 'd.get("version_match", {}).get("match", "")')"
  EXT="$(status_field 'd.get("extension_version", "")')"
  if [ "$MATCH" = "ok" ]; then
    echo "   版本匹配：扩展 $EXT = 桥接 $("$OUT" -v | awk '{print $2}')"
    echo "   诊断页：$BASE/"
    exit 0
  fi
  # 扩展落后于桥接时桥接已自动让它重载；重载期间连接会断开一下，继续等到 ok
  sleep 2
done
echo "   桥接已启动，但尚未匹配：match=${MATCH:-未连接} extension=${EXT:-未连接}。打开诊断页 $BASE/ 看处理步骤（扩展 < 0.5.0 需人工到 chrome://extensions 重载）。"
exit 5
