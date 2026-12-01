package bridge

const ExtensionVersion = "0.4.1"

const (
	CodeOK                    = 0
	CodeInvalidJSON           = 1000
	CodeInvalidParam          = 1001
	CodeUnauthorized          = 1002
	CodePageNotFound          = 2000
	CodeActionFailed          = 2002
	CodeExtensionDisconnected = 2100
	CodeCommandTimeout        = 2101
	CodeHumanWaitTimeout      = 2102
	// CodeCaptureFailed reports a screenshot that could not be captured or
	// composed: the visible window capture failed or the stitched full-page
	// image exceeded the pixel budget.
	CodeCaptureFailed = 2103
	CodeInternal      = 3000
)

// Envelope is shared by the REST API and the MCP HTTP client.
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Command is the single request shape sent to the extension Service Worker.
type Command struct {
	Type   string         `json:"type"`
	ID     string         `json:"id"`
	Action string         `json:"action"`
	PageID string         `json:"page_id,omitempty"`
	Params map[string]any `json:"params,omitempty"`
}

// CommandResult correlates an extension response with its original request.
type CommandResult struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	OK      bool   `json:"ok"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
	Data    any    `json:"data,omitempty"`
}

type pageRequest struct {
	PageID string         `json:"page_id"`
	Params map[string]any `json:"params,omitempty"`
}

type newPageRequest struct {
	URL       string `json:"url"`
	Active    *bool  `json:"active,omitempty"`
	TimeoutMS int    `json:"timeout_ms,omitempty"`
}

type controlRequest struct {
	PageID string         `json:"page_id"`
	Action string         `json:"action"`
	Params map[string]any `json:"params,omitempty"`
}

type lookRequest struct {
	PageID string         `json:"page_id"`
	Info   string         `json:"info"`
	Params map[string]any `json:"params,omitempty"`
}

type configRequest struct {
	IdleCloseMS *int `json:"idle_close_ms,omitempty"`
}

type waitHumanRequest struct {
	PageID    string         `json:"page_id"`
	TimeoutMS int            `json:"timeout_ms,omitempty"`
	Message   string         `json:"message,omitempty"`
	Ready     map[string]any `json:"ready"`
}
