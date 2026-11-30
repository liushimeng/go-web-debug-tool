// Package bridge implements the GoWebDebugTool non-CDP Chrome plugin bridge.
//
// 目录标识：chrome_plugin_none_cdp。
// 该桥接通过本地 HTTP/WebSocket 与 MV3 扩展通信，配合独立的 stdio MCP 进程，
// 在用户日常使用的 Chrome 中操作显式受管的标签页。整条链路不使用 CDP、
// 不使用 chrome.debugger，也不启用远程调试端口。
//
// Agent 入口文档：../CLAUDE.md 与 ../AGENTS.md（内容一致）。
package bridge
