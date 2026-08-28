#!/usr/bin/env bash
# scripts/finish_main_default.sh
#
# 把 Gitee 仓库的默认分支切到 main，然后删除 master 分支。
#
# 使用流程:
#   1. 在浏览器打开 https://gitee.com/liushimeng109117198_admin/go-web-debug-tool/settings
#      「默认分支」一项从 master 改成 main，保存
#      (Gitee 不会自动 push 远端通知，这一步必须人工)
#   2. 再执行本脚本:
#      GITEE_TOKEN=xxx ./scripts/finish_main_default.sh
#   或者直接执行(只删 master，不改 default_branch):
#      ./scripts/finish_main_default.sh --delete-only
#
# 退出码:
#   0 全部成功
#   1 参数错误
#   2 default_branch 切换失败
#   3 master 删除失败

set -euo pipefail

REPO="liushimeng109117198_admin/go-web-debug-tool"
API="https://gitee.com/api/v5"
MODE="${1:-all}"

case "$MODE" in
    all)
        : "${GITEE_TOKEN:?GITEE_TOKEN env var is required for 'all' mode}"
        echo "==> Step 1/2: PATCH default_branch=main via Gitee API..."
        RESP=$(curl -sS -X PATCH "$API/repos/$REPO" \
            -H "Content-Type: application/json" \
            -H "Authorization: token $GITEE_TOKEN" \
            -d '{"default_branch":"main"}')
        echo "$RESP" | head -c 200
        echo
        if ! echo "$RESP" | grep -q '"default_branch":"main"'; then
            echo "ERROR: default_branch switch failed" >&2
            exit 2
        fi
        echo "==> default_branch 已切换到 main"
        ;&  # fallthrough
    delete-only)
        echo "==> Step 2/2: git push origin --delete master..."
        if ! git push origin --delete master; then
            echo "ERROR: master 删除失败" >&2
            exit 3
        fi
        echo "==> master 已删除"
        ;;
    *)
        echo "Usage: $0 [all|delete-only]" >&2
        echo "  all          : PATCH default_branch=main + delete master (need GITEE_TOKEN)" >&2
        echo "  delete-only  : 仅删除 master (default_branch 必须已先切到 main)" >&2
        exit 1
        ;;
esac

echo
echo "==> 验证最终状态:"
git ls-remote --heads origin
curl -sS "$API/repos/$REPO" | python3 -c "import json,sys; d=json.load(sys.stdin); print('default_branch =', d['default_branch'])"
