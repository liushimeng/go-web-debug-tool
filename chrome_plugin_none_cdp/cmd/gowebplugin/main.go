// Command gowebplugin is the chrome_plugin_none_cdp entry point.
//
// 默认运行本地桥接服务（HTTP + WebSocket）；-mcp 以独立 stdio MCP 进程运行。
// 对应的 Chrome 侧为 MV3 扩展，全链路不使用 CDP。详见 ../../CLAUDE.md。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	bridge "github.com/liusm191/GoWebDebugTool/chrome_plugin_none_cdp/bridge"
)

var version = bridge.ExtensionVersion

func main() {
	var configPath string
	var mcp bool
	var showVersion bool
	flag.StringVar(&configPath, "c", "./chrome_plugin_none_cdp/bridge.conf", "bridge config path")
	flag.BoolVar(&mcp, "mcp", false, "run the independent stdio MCP server")
	flag.BoolVar(&showVersion, "v", false, "print version and exit")
	flag.Parse()
	if showVersion {
		fmt.Printf("gowebplugin %s (non-CDP)\n", version)
		return
	}
	cfg, err := bridge.LoadConfig(configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if mcp {
		client := bridge.NewClient(cfg.HTTPBaseURL(), cfg.AuthToken)
		if err := bridge.ServeMCP(context.Background(), os.Stdin, os.Stdout, os.Stderr, client); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}

	logger := log.New(os.Stderr, "gowebplugin: ", log.LstdFlags)
	server := bridge.NewServer(cfg, logger)
	server.SetConfigPath(configPath)
	errCh := make(chan error, 1)
	go func() { errCh <- server.Start() }()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	select {
	case sig := <-sigCh:
		logger.Printf("received %s, shutting down", sig)
	case err := <-errCh:
		if err != nil {
			logger.Print(err)
			os.Exit(1)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		logger.Printf("shutdown: %v", err)
	}
}
