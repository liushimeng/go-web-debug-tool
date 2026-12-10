package main

import "errors"

// Error codes per the GoWebDebugTool shared spec.
const (
	CodeOK              = 0
	CodeInvalidJSON     = 1000
	CodeInvalidParam    = 1001
	CodeUnauthorized    = 1002
	CodePageNotFound    = 2000
	CodeCDPDisconnected = 2001
	CodeActionFailed    = 2002
	CodePageCrashed     = 2003
	CodeInternal        = 3000
	// CodeRecordingFailed 是网页录制专用错误：会话不存在/冲突、采集失败、
	// ffmpeg 合成失败、输出目录不可写等。与插件模式同号，便于双模式共用客户端。
	CodeRecordingFailed = 2104
)

// Typed errors used internally and mapped to envelope codes at the HTTP boundary.
var (
	ErrInvalidJSON     = errors.New("invalid JSON body")
	ErrInvalidParam    = errors.New("missing or invalid parameter")
	ErrUnauthorized    = errors.New("unauthorized")
	ErrPageNotFound    = errors.New("page_id not found")
	ErrCDPDisconnected = errors.New("CDP disconnected")
	ErrActionFailed    = errors.New("action execution failed")
	ErrPageCrashed     = errors.New("page crashed")
	ErrInternal        = errors.New("internal server error")
	// ErrRecordingFailed 录制专用失败（映射到 CodeRecordingFailed=2104）
	ErrRecordingFailed = errors.New("recording failed")
	ErrMaxPages        = errors.New("max_pages exceeded")
)

// CodeForError maps a sentinel error to the canonical envelope code.
func CodeForError(err error) int {
	switch {
	case err == nil:
		return CodeOK
	case errors.Is(err, ErrInvalidJSON):
		return CodeInvalidJSON
	case errors.Is(err, ErrInvalidParam):
		return CodeInvalidParam
	case errors.Is(err, ErrUnauthorized):
		return CodeUnauthorized
	case errors.Is(err, ErrPageNotFound):
		return CodePageNotFound
	case errors.Is(err, ErrCDPDisconnected):
		return CodeCDPDisconnected
	case errors.Is(err, ErrActionFailed):
		return CodeActionFailed
	case errors.Is(err, ErrPageCrashed):
		return CodePageCrashed
	default:
		return CodeInternal
	}
}
