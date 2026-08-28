# 贡献指南

感谢你有兴趣为 **GoWebDebugTool** 添砖加瓦！本文档描述了从环境准备到 PR 合并的完整流程。

## 1. 开发环境

- Go 1.22+
- Chrome / Chromium 已安装(`google-chrome --version` 能输出版本号)
- Linux / macOS / WSL2
- 推荐使用 [`Claude Code`](https://claude.com/claude-code) 或同类 AI Agent 工具,本项目
  内建了完整的 [`CLAUDE.md`](./CLAUDE.md) 上下文。

## 2. 工作流程

1. **Fork** 本仓库,从 `main` 切出你的特性分支:
   ```bash
   git checkout -b feat/your-feature
   ```

2. **修改前先读文档**:接口字段、错误码、行为的权威定义在 [`MCP_Proc_Def.md`](./MCP_Proc_Def.md);
   修改任何 HTTP 接口,必须 **在同一个 commit 内** 完成代码 + 文档 + 测试三件事
   (详见 [`CLAUDE.md`](./CLAUDE.md) §6)。

3. **本地验证**:
   ```bash
   go build ./...
   go test ./...
   go vet ./...
   ```

4. **提交信息**:使用中文,格式 `类型: 简要说明`,例如:
   - `功能: 新增 action=scroll_to_bottom`
   - `修复: [T1-T2] 20260827_141812 工具报告 2 个缺陷`
   - `文档: 补充 info=lighthouse 的并发限制说明`

5. **推送并发起 PR**,PR 描述里:
   - 列出本次改动点
   - 关联相关 issue / 报告
   - 附上 `go test ./...` 输出

## 3. 代码风格

- 单文件 `< 1500` 行,`*.md` `< 800` 行(硬性约束,CI 会卡)。
- 文件名 `snake_case.go`,导出符号 `PascalCase`,错误码 `ErrXxx`。
- HTTP 路径 `/PascalCase`,action / info 名 `snake_case`。
- 任何错误一律走 `writeError(w, code, msg)`,**不要** 直接 `http.Error`。

## 4. 报告 Bug / 提出建议

- 🐛 [报告 Bug](https://gitee.com/liushimeng109117198_admin/go-web-debug-tool/issues/new?issue_template=bug_report)
- ✨ [提出建议](https://gitee.com/liushimeng109117198_admin/go-web-debug-tool/issues/new?issue_template=feature_request)

## 5. 行为准则

参与本项目即表示你同意遵守 [CODE_OF_CONDUCT.md](./CODE_OF_CONDUCT.md)。

## 6. 安全问题

请 **不要** 在公开 issue 里报告安全问题,详见 [SECURITY.md](./SECURITY.md)。
