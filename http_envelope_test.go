package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestWriteOKShape(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteOK(rr, map[string]any{"hello": "world"})

	if ct := rr.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content-type: want application/json, got %q", ct)
	}

	var env Envelope
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Code != 0 {
		t.Errorf("code: want 0, got %d", env.Code)
	}
	if env.Message != "ok" {
		t.Errorf("message: want ok, got %q", env.Message)
	}
	data, ok := env.Data.(map[string]any)
	if !ok {
		t.Fatalf("data not a map: %T", env.Data)
	}
	if data["hello"] != "world" {
		t.Errorf("data.hello: want world, got %v", data["hello"])
	}
}

func TestWriteErrShape(t *testing.T) {
	rr := httptest.NewRecorder()
	WriteErr(rr, CodeInvalidParam, "boom")

	var env Envelope
	if err := json.Unmarshal(rr.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if env.Code != CodeInvalidParam {
		t.Errorf("code: want %d, got %d", CodeInvalidParam, env.Code)
	}
	if env.Message != "boom" {
		t.Errorf("message: want boom, got %q", env.Message)
	}
}

func TestErrorCodeMapping(t *testing.T) {
	cases := []struct {
		err  error
		want int
	}{
		{nil, CodeOK},
		{ErrInvalidJSON, CodeInvalidJSON},
		{ErrInvalidParam, CodeInvalidParam},
		{ErrUnauthorized, CodeUnauthorized},
		{ErrPageNotFound, CodePageNotFound},
		{ErrCDPDisconnected, CodeCDPDisconnected},
		{ErrActionFailed, CodeActionFailed},
		{ErrPageCrashed, CodePageCrashed},
	}
	for _, c := range cases {
		if got := CodeForError(c.err); got != c.want {
			t.Errorf("CodeForError(%v): want %d, got %d", c.err, c.want, got)
		}
	}
}
