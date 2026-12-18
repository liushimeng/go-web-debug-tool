// chrome_plugin_none_cdp — 扩展 ↔ 桥接的协议版本（版本匹配用）。
// 由 service_worker.js 通过 importScripts 载入；hello 上报 protocol_version，与桥接
// bridge/compat.go 的 ProtocolVersion 不一致时，除清理类命令外一律被拒（2105）。
// 只有出现不兼容的报文变更时才递增；bridge/manifest_test.go 断言两处一致。
const EXTENSION_PROTOCOL_VERSION = 1;
