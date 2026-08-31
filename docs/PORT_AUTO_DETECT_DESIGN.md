# PORT_AUTO_DETECT_DESIGN.md — 监听端口自动探测与回写设计

> 本文档描述 GoWebDebugTool 在同一服务器多实例运行场景下，
> 监听端口自动探测、递增、回写配置文件的完整解决方案。

---

## 1. 背景与需求

### 1.1 问题

同一台机器上运行多个 GoWebDebugTool 实例时（不同项目目录各部署一份），
默认监听端口 `28999` 会冲突。需要一种机制让每个实例自动获得可用端口。

### 1.2 需求清单

| # | 需求 | 说明 |
|---|------|------|
| R1 | 默认值内置 | `GoWebDebugTool.conf` 的每个字段在代码中都有默认值 |
| R2 | conf 本地保留、git 忽略 | `GoWebDebugTool.conf` 必须被 `.gitignore` 排除，且从 git 仓库移除追踪 |
| R3 | 端口自动探测 | `listen_port` 被占用时自动 +1 递增，循环直到找到可用端口 |
| R4 | 回写配置 | 探测到的可用端口回写到 `GoWebDebugTool.conf`，下次复用 |
| R5 | MCP 文档不写死端口 | `MCP_Proc_Def.md` 等文档中的端口引用改为"读取配置文件获取" |
| R6 | 脚本与程序双保险 | `rebuild_restart_app.sh` 与 Go 程序本身都具备端口探测能力 |

---

## 2. 总体架构

```
┌─────────────────────────────────────────────────────────────┐
│                    启动流程 (main.go)                        │
├─────────────────────────────────────────────────────────────┤
│                                                             │
│  1. LoadOrCreateConfig()                                    │
│     └─ 加载 GoWebDebugTool.conf，缺失字段填充默认值          │
│                                                             │
│  2. 命令行参数覆盖 (--port)                                  │
│     └─ 若用户指定 --port，以此作为探测起点                   │
│                                                             │
│  3. ResolveAvailablePort()                                  │
│     ├─ ProbePort(host, port) — 尝试 net.Listen              │
│     ├─ 若失败，port++，最多尝试 maxRetries 次                │
│     └─ 返回第一个可用端口                                    │
│                                                             │
│  4. WriteBackPort()                                         │
│     └─ 若探测到的端口 ≠ 配置端口，回写 conf 文件             │
│                                                             │
│  5. NewHTTPServer(resolvedPort)                             │
│     └─ 使用最终确定的端口启动 HTTP 服务                      │
│                                                             │
└─────────────────────────────────────────────────────────────┘
```

### 2.1 双保险机制

端口探测在两个层面都有实现，互不依赖：

| 层面 | 文件 | 触发时机 | 说明 |
|------|------|----------|------|
| **脚本层** | `rebuild_restart_app.sh` | 服务启动前 | 使用 `ss`/`netstat`/`lsof` 检测端口占用 |
| **程序层** | `config.go` + `main.go` | 服务启动时 | 使用 `net.Listen` 真实尝试绑定 |

**好处**：
- 即使不通过脚本启动（如直接 `./GoWebDebugTool`），也能自动避免冲突
- 脚本层预先探测可以减少"启动-失败-重试"的开销
- 程序层是兜底保障，确保任何启动路径都安全

---

## 3. 模块设计

### 3.1 新增函数 (config.go)

```go
// ProbePort 探测指定端口是否可用。
// 返回 nil 表示端口可用；返回 error（端口被占用/权限不足等）表示不可用。
// 实现：尝试 net.Listen("tcp", "host:port")，成功即关闭。
func ProbePort(host string, port int) error

// ResolveAvailablePort 从 startPort 开始，递增查找可用端口。
// 参数：
//   - host: 监听主机
//   - startPort: 起始探测端口
//   - maxRetries: 最大递增次数
// 返回：
//   - 第一个可用的端口号
//   - 错误（若 startPort + maxRetries 范围内无可用端口）
func ResolveAvailablePort(host string, startPort, maxRetries int) (int, error)

// WriteBackPort 将探测到的端口写回配置文件。
// 仅在端口发生变化时写入，避免无谓的磁盘 I/O。
// 使用 atomic write（先写临时文件再 rename）保证配置完整性。
func WriteBackPort(path string, port int) error
```

### 3.2 修改 main.go 启动流程

**修改前**：
```go
cfg, err := LoadOrCreateConfig(flagConfig)
if flagPort > 0 {
    cfg.ListenPort = flagPort
}
// ... 直接使用 cfg.ListenPort 启动服务
```

**修改后**：
```go
cfg, err := LoadOrCreateConfig(flagConfig)
if err != nil {
    fmt.Fprintln(os.Stderr, err.Error())
    os.Exit(2)
}

// 确定探测起点：--port 参数 > 配置文件 > 默认值 28999
startPort := cfg.ListenPort
if flagPort > 0 {
    startPort = flagPort
}

// 自动探测可用端口
resolvedPort, err := ResolveAvailablePort(cfg.ListenHost, startPort, 50)
if err != nil {
    fmt.Fprintf(os.Stderr, "no free port found starting from %d: %v\n", startPort, err)
    os.Exit(3)
}

// 端口变化时回写配置文件
if resolvedPort != cfg.ListenPort {
    logger.Warnf("port %d occupied, auto-resolved to %d, writing back to %s",
        cfg.ListenPort, resolvedPort, flagConfig)
    if err := WriteBackPort(flagConfig, resolvedPort); err != nil {
        logger.Warnf("failed to write back port: %v", err)
    }
    cfg.ListenPort = resolvedPort
}

// ... 使用 cfg.ListenPort（已更新为 resolvedPort）启动服务
```

### 3.3 端口探测实现细节

**ProbePort**：
```go
func ProbePort(host string, port int) error {
    addr := net.JoinHostPort(host, strconv.Itoa(port))
    ln, err := net.Listen("tcp", addr)
    if err != nil {
        return err
    }
    ln.Close()
    return nil
}
```

**为什么用 `net.Listen` 而不是外部命令**：
- 跨平台（Windows/macOS/Linux 通用）
- 精确检测 TCP 监听占用（与 HTTP 服务实际绑定行为一致）
- 无外部依赖（`ss`/`netstat`/`lsof` 在某些容器中不可用）
- 原子性检测（避免 check-then-use 的竞态窗口）

**竞态窗口说明**：
`net.Listen` 成功后立即关闭，再重新 `ListenAndServe` 之间存在极小的时间窗口，
理论上另一个进程可能抢走该端口。但实践中：
1. 脚本层已预先探测，减少窗口期
2. 单台机器上启动间隔通常 > 1 秒
3. 即使发生，HTTP 服务会启动失败，日志清晰，用户可感知

### 3.4 回写配置实现

**WriteBackPort**：
```go
func WriteBackPort(path string, port int) error {
    // 1. 读取现有配置
    raw, err := os.ReadFile(path)
    // 2. 解析为 map
    var m map[string]json.RawMessage
    json.Unmarshal(raw, &m)
    // 3. 更新 listen_port
    m["listen_port"] = json.RawMessage(strconv.Itoa(port))
    // 4. 序列化
    buf, _ := json.MarshalIndent(m, "", "  ")
    // 5. 原子写入（tmp + rename）
    tmp := path + ".tmp"
    os.WriteFile(tmp, buf, 0o644)
    return os.Rename(tmp, path)
}
```

**关键设计**：
- 使用 `map[string]json.RawMessage` 保留用户配置中其他字段的原顺序
- 仅在端口变化时才写，避免无谓磁盘操作
- 原子写入防止进程被 kill 时配置损坏

---

## 4. 错误码设计

新增退出码：

| 退出码 | 含义 | 触发条件 |
|--------|------|----------|
| 2 | 配置错误 | JSON 解析失败、字段校验失败（已有） |
| 3 | 端口探测失败 | `startPort` 到 `startPort + maxRetries` 范围内无可用端口 |

---

## 5. 文档更新

### 5.1 MCP_Proc_Def.md 修改

**修改前**（§3 服务地址与认证）：
```
- 监听地址：`http://<listen_host>:<listen_port>`，默认 `http://localhost:28999`。
```

**修改后**：
```
- 监听地址：`http://<listen_host>:<listen_port>`，默认 `http://localhost:28999`。
  实际端口在启动时从 `GoWebDebugTool.conf` 的 `listen_port` 读取，若被占用则自动递增。
  Agent 应从配置文件读取实际端口，而非硬编码。
```

### 5.2 MULTI_INSTANCE.md 修改

新增"程序层端口探测"章节，说明 Go 代码层面的自动探测能力。

### 5.3 CLAUDE.md / AGENTS.md 同步

更新 §2 编译/运行/测试 表格，补充端口自动探测说明。

---

## 6. 测试策略

### 6.1 单元测试

| 测试用例 | 说明 |
|----------|------|
| TestProbePort_Available | 探测可用端口，返回 nil |
| TestProbePort_Occupied | 探测被占用端口，返回 error |
| TestResolveAvailablePort_FirstAvailable | 第一个端口即可用 |
| TestResolveAvailablePort_SkipOccupied | 跳过被占用端口，返回下一个可用 |
| TestResolveAvailablePort_AllOccupied | 所有端口被占用，返回 error |
| TestWriteBackPort_PortChanged | 端口变化时成功回写 |
| TestWriteBackPort_NoChange | 端口未变化时不写入 |

### 6.2 集成测试

手动验证：
1. 启动第一个实例（端口 28999）
2. 启动第二个实例（自动获得 29000）
3. 检查两个实例的配置文件端口正确
4. 检查两个实例的服务正常响应

---

## 7. 兼容性分析

| 场景 | 影响 | 说明 |
|------|------|------|
| 现有用户 | 无感 | 默认端口 28999 未变，探测逻辑仅在冲突时触发 |
| `--port` 参数用户 | 增强 | `--port` 现在作为探测起点，冲突时自动递增 |
| `rebuild_restart_app.sh` 用户 | 兼容 | 脚本仍预探测，程序层兜底，双重保障 |
| Docker/K8s 用户 | 增强 | `net.Listen` 跨平台，容器内无需额外工具 |

---

## 8. 实现步骤

1. **创建本文档** (`docs/PORT_AUTO_DETECT_DESIGN.md`)
2. **实现 `config.go` 端口探测函数**
   - `ProbePort(host, port)`
   - `ResolveAvailablePort(host, startPort, maxRetries)`
   - `WriteBackPort(path, port)`
3. **修改 `main.go` 启动流程**
   - 调用 `ResolveAvailablePort`
   - 调用 `WriteBackPort`（仅在端口变化时）
4. **添加单元测试** (`config_port_test.go`)
5. **更新文档**
   - `MCP_Proc_Def.md` §3
   - `MULTI_INSTANCE.md` 新增程序层探测章节
   - `CLAUDE.md` 补充说明
6. **编译验证**
   - `go build` 通过
   - `go test ./...` 通过
7. **功能验证**
   - 启动两个实例，验证端口自动分配
8. **Git 提交**
