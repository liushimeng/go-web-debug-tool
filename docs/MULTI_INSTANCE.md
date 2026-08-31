# MULTI_INSTANCE.md — 多实例运行指南

> 本文档说明如何在同一台机器上运行多个 GoWebDebugTool 实例，避免端口冲突。

---

## 1. 背景

GoWebDebugTool 是一个 MCP 服务，通过 HTTP 接口驱动 Chrome 浏览器完成自动化调试。
在以下场景中，同一台机器需要同时运行多个实例：

- **多个项目目录**各自部署一份工具，服务不同的 Agent 任务。
- **CI/CD 并行任务**需要隔离的浏览器环境。
- **开发 + 测试**同时进行，需要独立的调试实例。

核心冲突点：**端口**。默认端口 `28999` 只能被一个实例占用。

---

## 2. 端口自动分配机制

### 2.1 脚本层面 (`rebuild_restart_app.sh`)

脚本在启动服务前执行端口检测：

1. 从 `GoWebDebugTool.conf` 读取 `listen_port`（默认 28999）。
2. 使用 `ss` / `netstat` / `lsof` 检测该端口是否被占用。
3. 若被占用，依次尝试 `listen_port + 1`、`listen_port + 2` ... 最多尝试 50 个端口。
4. 找到空闲端口后，更新 `GoWebDebugTool.conf` 的 `listen_port` 字段。
5. 用更新后的配置启动服务。

### 2.2 程序层面 (端口自动探测)

Go 程序本身内置端口自动探测能力（双保险之一）：

**探测流程**：
1. 从 `GoWebDebugTool.conf` 读取 `listen_port`（默认 28999）。
2. 若用户通过 `--port` 指定端口，以此作为探测起点。
3. 调用 `ProbePort(host, port)` 尝试 `net.Listen`，成功即认为可用。
4. 若端口被占用，`port++` 继续探测，最多递增 50 次。
5. 找到可用端口后，调用 `WriteBackPort()` 将新端口**回写到配置文件**供下次复用。
6. 若 50 次内无可用端口，进程以退出码 `3` 终止。

**关键函数**（定义在 `config.go`）：
- `ProbePort(host, port)` — 探测单个端口是否可用
- `ResolveAvailablePort(host, startPort, maxRetries)` — 递增探测可用端口
- `WriteBackPort(path, port)` — 将探测到的端口回写配置文件

**使用 `--port` 参数**：
```bash
./GoWebDebugTool --port 29001
```
此参数作为探测起点，若被占用仍会自动递增。会被传递给守护进程子进程，确保重启后端口一致。

> **为什么双保险？** 脚本层预先探测可以减少启动开销，程序层兜底确保即使直接运行（不通过脚本）也能避免冲突。

### 2.3 PID 文件隔离

每个实例的 PID 文件名包含端口号：

```
GoWebDebugTool.28999.pid   # 端口 28999 的实例
GoWebDebugTool.29000.pid   # 端口 29000 的实例
```

这样 `-u` 停止命令能精确匹配目标实例，不会误停其他实例。

---

## 3. 使用方式

### 3.1 推荐方式：使用 `rebuild_restart_app.sh`

```bash
# 实例 A（自动获得端口 28999）
cd /path/to/project-a/go-web-debug-tool
./rebuild_restart_app.sh

# 实例 B（自动获得端口 29000）
cd /path/to/project-b/go-web-debug-tool
./rebuild_restart_app.sh
```

脚本输出示例：
```
🔧 Instance: project-b
▶ Step 1: stopping any running instance (port=28999)...
✅ stop step finished
▶ Step 2: building GoWebDebugTool...
✅ build ok
▶ Step 3: checking port and preparing config...
  ℹ️  port 28999 is occupied, trying next...
  ⚠️  port 28999 occupied, using port 29000 instead
▶ Step 4: starting new service (detached, port=29000)...
✅ launch invoked
▶ Step 5: waiting for pid file (up to 5s)...
✅ GoWebDebugTool running (instance=project-b, pid=12345, port=29000)
```

### 3.2 手动指定端口

```bash
./GoWebDebugTool -d --port 29001 --instance-name my-debug
```

### 3.3 停止指定实例

```bash
# 方式 1：在实例目录内停止
cd /path/to/instance-dir
./GoWebDebugTool -u

# 方式 2：指定配置文件停止
./GoWebDebugTool -u -c /path/to/GoWebDebugTool.conf
```

### 3.4 查看所有运行中的实例

```bash
# 通过 PID 文件查找
find /path/to/install -name "GoWebDebugTool.*.pid" -exec sh -c '
  port=$(basename "$1" | sed "s/GoWebDebugTool\.\(.*\)\.pid/\1/")
  pid=$(cat "$1")
  echo "port=$port pid=$pid dir=$(dirname "$1")"
' _ {} \;

# 通过进程查找
ps aux | grep GoWebDebugTool | grep -v grep
```

---

## 4. Agent 接入多实例

当 Agent（如 Claude Code）需要连接特定实例时，需知道该实例的端口号。

### 4.1 从配置文件读取端口

```bash
# jq
jq -r '.listen_port' /path/to/GoWebDebugTool.conf

# python3
python3 -c "import json; print(json.load(open('/path/to/GoWebDebugTool.conf'))['listen_port'])"
```

### 4.2 MCP 配置示例

> **重要**：端口可能因自动探测而变化。以下示例中的端口号仅供参考，
> 实际使用时请从 `GoWebDebugTool.conf` 读取，或通过启动脚本输出获取。

```json
{
  "mcpServers": {
    "gwdt-project-a": {
      "command": "curl",
      "args": ["-s", "http://localhost:28999"],
      "description": "请从 GoWebDebugTool.conf 的 listen_port 字段确认实际端口"
    },
    "gwdt-project-b": {
      "command": "curl",
      "args": ["-s", "http://localhost:29000"],
      "description": "端口为自动探测结果，非固定值"
    }
  }
}
```

**推荐做法**：在 MCP 配置前，先从配置文件读取端口：
```bash
PORT=$(jq -r '.listen_port' /path/to/GoWebDebugTool.conf)
echo "使用端口: $PORT"
```

---

## 5. 配置文件隔离策略

| 场景 | 配置文件 | PID 文件 | 日志文件 |
|------|----------|----------|----------|
| 单实例（默认） | `GoWebDebugTool.conf` | `GoWebDebugTool.<port>.pid` | `GoWebDebugTool.<port>.log` |
| 多实例（同目录） | 不支持，需使用不同目录 | — | — |
| 多实例（不同目录） | 各自目录下的 `GoWebDebugTool.conf` | 自动隔离 | 自动隔离 |

> **注意**：同一目录下运行多个实例不被支持。多实例必须部署在不同目录中。

---

## 6. 注意事项

1. **Chrome 用户数据目录**：多个实例不应共享同一个 `chrome_user_data_dir`，否则会导致 Chrome 锁冲突。留空（使用临时目录）是最安全的做法。

2. **远程调试端口**：若使用 `remote_debug_url` 连接外部 Chrome，确保每个实例连接不同的 Chrome 实例。

3. **资源消耗**：每个实例会启动独立的 Chrome 进程，注意内存和 CPU 消耗。

4. **日志查看**：多实例日志文件独立，通过端口号区分：
   ```bash
   tail -f GoWebDebugTool.28999.log
   tail -f GoWebDebugTool.29000.log
   ```
