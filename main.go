package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// Version is the build version tag (overridable via -ldflags).
var Version = "0.1.0"

func main() {
	var (
		flagDaemon       bool
		flagStop         bool
		flagConfig       string
		flagVersion      bool
		flagHelp         bool
		flagInstanceName string
		flagPort         int
	)
	flag.BoolVar(&flagDaemon, "d", false, "daemon mode (restart if already running)")
	flag.BoolVar(&flagStop, "u", false, "stop the running service via PID file")
	flag.StringVar(&flagConfig, "c", "./GoWebDebugTool.conf", "config file path")
	flag.BoolVar(&flagVersion, "v", false, "print version and exit")
	flag.BoolVar(&flagHelp, "h", false, "print help and exit")
	flag.StringVar(&flagInstanceName, "instance-name", "", "instance name for multi-instance identification (default: directory name)")
	flag.IntVar(&flagPort, "port", 0, "override listen_port (0 = use config value)")
	flag.Parse()

	if flagHelp {
		printHelp()
		return
	}
	if flagVersion {
		fmt.Printf("GoWebDebugTool %s\n", Version)
		return
	}

	cfg, err := LoadOrCreateConfig(flagConfig)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(2)
	}

	// 确定端口探测起点：--port 参数优先级高于配置文件
	startPort := cfg.ListenPort
	if flagPort > 0 {
		startPort = flagPort
	}

	// -u 只做停止：必须先于端口探测。否则本实例还在运行时，探测会把自己的监听端口
	// 当成「被占用」而顺延端口并回写配置，随后按新端口找不到 PID 文件——旧实例没停掉，
	// 配置里的 listen_port 还被改坏。
	if flagStop {
		if err := stopService(stopPIDFile(cfg, flagPort)); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
		fmt.Println("stopped")
		return
	}

	// -d（父进程）：同样先按 PID 文件停掉本端口的旧实例，再探测端口。
	// 不先停的话端口被旧实例占着，探测会顺延端口，结果是旧实例没停、又多起一个新端口的实例。
	isDaemonParent := flagDaemon && os.Getenv("GWDT_DAEMON_CHILD") == ""
	if isDaemonParent {
		if err := killExisting(stopPIDFile(cfg, flagPort)); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
	}

	// 自动探测可用端口（R3 端口自动探测需求）
	// 最多尝试 50 个端口（含 startPort 本身共 51 次探测）
	resolvedPort, err := ResolveAvailablePort(cfg.ListenHost, startPort, 50)
	if err != nil {
		fmt.Fprintf(os.Stderr, "❌ port auto-detect failed: no free port in [%d, %d]: %v\n",
			startPort, startPort+50, err)
		os.Exit(3)
	}

	// 端口变化时回写到配置文件（R4 回写配置需求）
	if resolvedPort != cfg.ListenPort {
		fmt.Fprintf(os.Stderr, "⚠️  port %d occupied, auto-resolved to %d, writing back to %s\n",
			cfg.ListenPort, resolvedPort, flagConfig)
		if err := WriteBackPort(flagConfig, resolvedPort); err != nil {
			fmt.Fprintf(os.Stderr, "⚠️  failed to write back port to config: %v\n", err)
		}
		cfg.ListenPort = resolvedPort
	}

	// 实例名：用于日志标识；PID/LOG 文件由端口隔离
	instanceName := flagInstanceName
	if instanceName == "" {
		cwd, _ := os.Getwd()
		instanceName = filepath.Base(cwd)
	}

	// PID/LOG 文件名按端口派生（多实例隔离），但不修改 cfg 字段——
	// 配置文件仍是用户配置面,运行时文件名通过 Effective*() 派生。
	effPIDFile := cfg.EffectivePIDFile(cfg.ListenPort)
	effLogFile := cfg.EffectiveLogFile(cfg.ListenPort)

	if isDaemonParent {
		// In daemon mode, kill any existing PID, then re-exec ourselves
		// detached. The respawned child runs in foreground mode but writes
		// its PID to the file and ignores the controlling terminal.
		if err := relaunchDetached(flagConfig, instanceName, flagPort); err != nil {
			fmt.Fprintln(os.Stderr, err.Error())
			os.Exit(1)
		}
		fmt.Println("started (daemon)")
		return
	}
	if flagDaemon {
		// Child: fall through to normal run, but write our PID.
	}

	// Write PID (foreground or daemon-child).
	if err := WritePID(effPIDFile, os.Getpid()); err != nil {
		fmt.Fprintf(os.Stderr, "warning: cannot write PID file: %v\n", err)
	}
	defer ClearPID(effPIDFile)

	logger := NewLogger(cfg.LogLevel, effLogFile)
	defer logger.Close()
	logger.Infof("GoWebDebugTool %s starting (instance=%s pid=%d port=%d)", Version, instanceName, os.Getpid(), cfg.ListenPort)

	// Startup Chrome cleanup：上一次进程被 SIGKILL 跳过了 allocCancel，
	// 由 chromedp.NewExecAllocator 拉起的 Chrome 进程可能残留为孤儿。
	// 这里扫描祖先链与本进程匹配的 Chrome 进程并强制 kill（PPid 白名单
	// 防止误杀用户工作流里的其它 Chrome）。
	if cfg.KillStaleChromeOnStartup {
		startupChromeCleanup(cfg, logger)
	}

	pm := NewPageManager(cfg, logger)
	pm.StartJanitor()
	server := NewHTTPServer(cfg, logger, pm)

	// graceful shutdown
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Start()
	}()

	select {
	case sig := <-sigCh:
		logger.Infof("received signal %s — shutting down", sig)
	case err := <-errCh:
		if err != nil {
			logger.Errorf("server error: %v", err)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Errorf("http shutdown: %v", err)
	}
	pm.Shutdown()
	logger.Infof("shutdown complete")
}

func printHelp() {
	fmt.Println(`GoWebDebugTool — MCP-style HTTP service driving Chrome via CDP.

Usage:
  GoWebDebugTool                        run in foreground
  GoWebDebugTool -d                     daemon mode (restart if already running)
  GoWebDebugTool -u                     stop the running service
  GoWebDebugTool -c PATH                alternate config path
  GoWebDebugTool --instance-name NAME   set instance name (for multi-instance, default: directory name)
  GoWebDebugTool --port PORT            override listen_port (for multi-instance port isolation)
  GoWebDebugTool -v                     print version
  GoWebDebugTool -h                     print this help

Multi-instance:
  Multiple instances can run on the same machine with different ports.
  Use rebuild_restart_app.sh which auto-detects occupied ports and
  assigns the next available port (starting from config listen_port).
  Each instance gets its own PID file: GoWebDebugTool.<port>.pid`)
}

// stopPIDFile 返回 -u / -d 停旧实例时使用的 PID 文件。端口取 --port 覆盖后的值，
// 不经过端口探测：探测可能顺延端口，而旧实例的 PID 文件永远按它实际监听的端口命名。
func stopPIDFile(cfg *Config, flagPort int) string {
	port := cfg.ListenPort
	if flagPort > 0 {
		port = flagPort
	}
	return cfg.EffectivePIDFile(port)
}

func stopService(pidFile string) error {
	pid, err := ReadPID(pidFile)
	if err != nil {
		return fmt.Errorf("read PID file: %w", err)
	}
	if pid == 0 {
		return fmt.Errorf("no PID file at %s; service not running", pidFile)
	}
	if err := KillByPID(pid, 5*time.Second); err != nil {
		return fmt.Errorf("kill pid %d: %w", pid, err)
	}
	return ClearPID(pidFile)
}

func killExisting(pidFile string) error {
	pid, err := ReadPID(pidFile)
	if err != nil || pid == 0 {
		return nil
	}
	if !PIDAlive(pid) {
		return ClearPID(pidFile)
	}
	if err := KillByPID(pid, 5*time.Second); err != nil {
		return err
	}
	return ClearPID(pidFile)
}

func relaunchDetached(configPath string, instanceName string, port int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	abs, _ := filepath.Abs(configPath)
	args := []string{"-d", "-c", abs}
	if instanceName != "" {
		args = append(args, "--instance-name", instanceName)
	}
	if port > 0 {
		args = append(args, "--port", fmt.Sprintf("%d", port))
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "GWDT_DAEMON_CHILD=1")
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.Stdin = nil
	cmd.SysProcAttr = detachedProcAttr()
	if err := cmd.Start(); err != nil {
		return err
	}
	// Release so the child outlives us.
	return cmd.Process.Release()
}

// startupChromeCleanup 在服务启动时主动清理残留的 Chrome 子进程。
//
// 设计要点：
//   - 只杀 "祖先链能追溯到上一次 GWDT 进程" 的 Chrome。其它 Chrome（用户
//     自己开的浏览器、CI 容器里其它工具拉起的）一概不动。
//   - 通过 IsAncestorOf(pid, previous_gwdt_pid) 做归属校验。
//   - 先 SIGTERM 5s grace，再 SIGKILL，避免长时间占用浏览器文件的页面写
//     不完整。
//   - 守护进程模式（pid 1 是 init）下没有"上一次进程"，跳过整个流程。
func startupChromeCleanup(cfg *Config, logger *Logger) {
	myPID := MyPID()
	// 我的直接父进程：守护进程模式下是 1，没有"上一次 GWDT"可关联。
	ppid := os.Getppid()
	if ppid <= 1 {
		if logger != nil {
			logger.Debugf("startup chrome cleanup: skipped (ppid=%d, no previous instance)", ppid)
		}
		return
	}
	// 枚举我 + 父进程 + 祖父进程子树（覆盖 daemon 链路）
	candidates := DescendantPIDs(ppid)
	candidates[myPID] = struct{}{}
	var chromePIDs []int
	for pid := range candidates {
		if IsChromeProcess(pid) {
			chromePIDs = append(chromePIDs, pid)
		}
	}
	if len(chromePIDs) == 0 {
		if logger != nil {
			logger.Debugf("startup chrome cleanup: no stale chrome processes found")
		}
		return
	}
	if logger != nil {
		logger.Infof("startup chrome cleanup: found %d stale chrome processes, killing", len(chromePIDs))
	}
	killed := KillProcessTree(chromePIDs, 5*time.Second, logger)
	if logger != nil {
		logger.Infof("startup chrome cleanup: hard-killed %d remaining chrome processes", killed)
	}
}
